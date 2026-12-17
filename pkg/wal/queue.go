// Package wal is a durable write-ahead log for asynchronous sinks. Records
// are JSON-appended to an active segment file; a segment that hits the line
// (or byte) cap is rotated and handed to the sink's flush function, and is
// deleted only once that flush succeeds. Segments left by a previous run are
// replayed by Recover, so a crash costs only what never reached the disk.
//
// The queue knows nothing about the sink: the record type is a type
// parameter and the remote write is the injected flush function, so it is
// testable without a server.
//
// Out of scope: deduplication of replayed segments (idempotency is the
// sink's concern), fsync-level durability (a power cut may lose the last
// OS-buffered window), and multi-node coordination — each process owns its
// own directory.
package wal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// writeBufferSize bounds how much of a batch reaches the OS per write call.
const writeBufferSize = 64 << 10

// Config holds the queue's tunables. Dir, FlushInterval, MaxLines and Logger
// are required; MaxBytes and MaxSegments may be left at zero to disable the
// byte cap and the disk cap respectively.
type Config struct {
	// Dir is the directory holding the active segment and the pending ones.
	Dir string

	// MaxLines rotates the active segment once it holds this many records.
	MaxLines int

	// MaxBytes rotates the active segment once it reaches this size,
	// whichever comes first with MaxLines. 0 disables the byte cap.
	MaxBytes int

	// FlushInterval is how often the background goroutine rotates and
	// flushes pending segments.
	FlushInterval time.Duration

	// MaxSegments caps how many pending segments may accumulate on disk.
	// When exceeded the oldest are dropped, counted in Dropped(), and their
	// records in relay_records_lost_total{kind=Kind}. 0 disables the cap.
	MaxSegments int

	// FlushOnRotate hands a segment to the flush function as soon as it
	// rotates on a full cap instead of on the next tick, so a busy queue
	// flushes in segment-sized steps rather than one tick-sized burst. After a
	// failed flush only the tick retries.
	FlushOnRotate bool

	// FlushWorkers is how many segments a flush pass reads and flushes at
	// once; above 1 the flush function must be safe for concurrent calls.
	// 0 or 1 flushes one at a time.
	FlushWorkers int

	// Kind labels the flush-lag metric and this queue's log lines
	// ("usage", "payload").
	Kind string

	Logger *slog.Logger
}

// Queue is the WAL for records of type T.
type Queue[T any] struct {
	cfg   Config
	dir   os.FileInfo
	flush func([]T) error
	log   *slog.Logger

	mu     sync.Mutex
	active *os.File
	writer *bufio.Writer
	lines  int
	bytes  int

	// line holds the record being appended, encoded by encoder; reused
	// under mu and copied into writer before the append returns.
	line    bytes.Buffer
	encoder *json.Encoder

	lastSegmentNano int64
	// segmentLines holds the line count of each segment this process
	// rotated, keyed by path, so the read-back sizes its slice once.
	segmentLines map[string]int

	// flushMu serializes FlushPending so the boot-time Recover() and the
	// background ticker can't process (and double-insert) the same segment.
	flushMu sync.Mutex

	dropped atomic.Uint64
	// failing is set while the last flush pass failed, so rotations stop
	// triggering retries.
	failing atomic.Bool
	rotated chan struct{}

	ticker *time.Ticker
	stop   chan struct{}
	done   chan struct{}
}

// Open creates the directory, opens the active segment, and starts the
// background rotate/flush ticker. Call Recover once afterwards to drain
// segments left by a previous run — the constructor does not, so callers can
// finish wiring the sink in between.
func Open[T any](cfg Config, flush func([]T) error) (*Queue[T], error) {
	dir, err := prepareDir(cfg)
	if err != nil {
		return nil, err
	}
	return openQueue(cfg, dir, flush)
}

func prepareDir(cfg Config) (os.FileInfo, error) {
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("wal/%s: mkdir: %w", cfg.Kind, err)
	}
	return os.Stat(cfg.Dir)
}

// Usage and payload can be configured independently, but their segment
// filenames are identical. Reject a second owner even through a path alias.
// Each process still needs its own volume or directory.
var owners = struct {
	sync.Mutex
	dirs map[os.FileInfo]struct{}
}{dirs: make(map[os.FileInfo]struct{})}

func releaseDir(dir os.FileInfo) {
	owners.Lock()
	delete(owners.dirs, dir)
	owners.Unlock()
}

func openQueue[T any](cfg Config, dir os.FileInfo, flush func([]T) error) (*Queue[T], error) {
	owners.Lock()
	for owned := range owners.dirs {
		if os.SameFile(owned, dir) {
			owners.Unlock()
			return nil, fmt.Errorf("wal/%s: directory %q already in use", cfg.Kind, cfg.Dir)
		}
	}
	owners.dirs[dir] = struct{}{}
	owners.Unlock()
	q := &Queue[T]{
		dir:          dir,
		cfg:          cfg,
		flush:        flush,
		log:          cfg.Logger.With("wal", cfg.Kind),
		segmentLines: make(map[string]int),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		rotated:      make(chan struct{}, 1),
	}
	q.encoder = json.NewEncoder(&q.line)
	if err := q.openActive(); err != nil {
		releaseDir(dir)
		return nil, err
	}
	q.ticker = time.NewTicker(cfg.FlushInterval)
	go q.background()
	return q, nil
}

// openActive opens (or creates) the active segment file, appending to any
// existing content from a previous run. Called only from Open and from
// rotateLocked (which holds mu).
func (q *Queue[T]) openActive() error {
	path := filepath.Join(q.cfg.Dir, ActiveName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("wal/%s: open active segment: %w", q.cfg.Kind, err)
	}

	// Count existing lines so the rotation threshold stays accurate.
	n, err := CountLines(path)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("wal/%s: count active lines: %w", q.cfg.Kind, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("wal/%s: stat active segment: %w", q.cfg.Kind, err)
	}

	q.active = f
	if q.writer == nil {
		q.writer = bufio.NewWriterSize(f, writeBufferSize)
	} else {
		q.writer.Reset(f)
	}
	q.lines = n
	q.bytes = int(info.Size())
	return nil
}

// Write appends rec to the active segment. Rotation happens synchronously
// when MaxLines (or MaxBytes) is reached.
func (q *Queue[T]) Write(rec T) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.releaseLineLocked()

	b, err := q.encodeLocked(rec)
	if err != nil {
		return fmt.Errorf("wal/%s: marshal record: %w", q.cfg.Kind, err)
	}
	if err := q.appendLocked(b); err != nil {
		return err
	}
	return q.writer.Flush()
}

// WriteBatch appends recs in order under one lock and flushes once, rotating
// mid-batch wherever Write would have. A record that fails to marshal is
// skipped and reported in the returned error; the rest are still written.
func (q *Queue[T]) WriteBatch(recs []T) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.releaseLineLocked()

	var marshalErr error
	skipped := 0
	for i := range recs {
		b, err := q.encodeLocked(recs[i])
		if err != nil {
			skipped++
			if marshalErr == nil {
				marshalErr = err
			}
			continue
		}
		if err := q.appendLocked(b); err != nil {
			return err
		}
	}
	if err := q.writer.Flush(); err != nil {
		return err
	}
	if marshalErr != nil {
		return fmt.Errorf("wal/%s: marshal: skipped %d of %d records: %w", q.cfg.Kind, skipped, len(recs), marshalErr)
	}
	return nil
}

// encodeLocked encodes rec into q.line as json.Marshal does, plus the
// trailing newline. The result is valid until the next call. Must be called
// with mu held.
func (q *Queue[T]) encodeLocked(rec T) ([]byte, error) {
	q.line.Reset()
	if err := q.encoder.Encode(rec); err != nil {
		return nil, err
	}
	return q.line.Bytes(), nil
}

// releaseLineLocked drops a line buffer grown past the write buffer, so one
// MB-scale payload record isn't kept alive between writes. Must be called
// with mu held.
func (q *Queue[T]) releaseLineLocked() {
	if q.line.Cap() > writeBufferSize {
		q.line = bytes.Buffer{}
	}
}

// appendLocked buffers one newline-terminated record line and rotates once
// the segment is full. Records count as accepted only after the caller's
// Flush returns: no fsync, so a process crash loses nothing accepted, a power
// cut may lose the last OS-buffered window. Must be called with mu held.
func (q *Queue[T]) appendLocked(line []byte) error {
	// Hand the OS whole lines, so a crash mid-batch tears at most the record
	// being written instead of one that straddles two writes.
	if q.writer.Buffered() > 0 && q.writer.Available() < len(line) {
		if err := q.writer.Flush(); err != nil {
			return err
		}
	}
	// bufio copies line or writes it through before returning; it keeps no
	// reference, so q.line is free for the next record.
	if _, err := q.writer.Write(line); err != nil {
		return err
	}
	q.lines++
	q.bytes += len(line)

	if q.lines >= q.cfg.MaxLines || (q.cfg.MaxBytes > 0 && q.bytes >= q.cfg.MaxBytes) {
		if err := q.rotateLocked(); err != nil {
			q.log.Warn("wal: rotate on full", "err", err)
		} else if q.cfg.FlushOnRotate && !q.failing.Load() {
			select {
			case q.rotated <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

// rotateLocked closes the active file, renames it to a timestamped segment,
// and opens a fresh active file. Must be called with mu held.
func (q *Queue[T]) rotateLocked() error {
	if q.lines == 0 {
		return nil
	}

	if err := q.writer.Flush(); err != nil {
		return err
	}
	if err := q.active.Close(); err != nil {
		return err
	}

	src := filepath.Join(q.cfg.Dir, ActiveName)
	// Rotations inside one batch can land on the same clock reading; a
	// repeated name would rename over the previous segment.
	nano := max(time.Now().UnixNano(), q.lastSegmentNano+1)
	q.lastSegmentNano = nano
	dst := filepath.Join(q.cfg.Dir, fmt.Sprintf("%s%d.jsonl", segmentPrefix, nano))
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	q.segmentLines[dst] = q.lines

	return q.openActive()
}

// Recover drains any segments left from a previous run (including an
// active segment that was never cleanly rotated).
func (q *Queue[T]) Recover() {
	// Rename any leftover active segment first so it joins the normal
	// flush queue.
	q.mu.Lock()
	err := q.rotateLocked()
	q.mu.Unlock()
	if err != nil {
		q.log.Warn("wal: recover: rotate active", "err", err)
	}
	q.FlushPending()
}

func (q *Queue[T]) background() {
	defer close(q.done)
	for {
		select {
		case <-q.stop:
			return
		case <-q.rotated:
			q.FlushPending()
		case <-q.ticker.C:
			q.mu.Lock()
			err := q.rotateLocked()
			q.mu.Unlock()
			if err != nil {
				q.log.Warn("wal: tick rotate", "err", err)
			}
			q.FlushPending()
		}
	}
}

// StopBackground stops the rotate/flush ticker without a final flush — the
// crash-equivalent shutdown. Close is the normal path.
func (q *Queue[T]) StopBackground() {
	q.stopTicker()
	_ = q.active.Close()
	releaseDir(q.dir)
}

func (q *Queue[T]) stopTicker() {
	q.ticker.Stop()
	close(q.stop)
	<-q.done
}

// Close stops the background goroutine, rotates the active segment, and runs
// a final flush pass. Unacknowledged segments remain on disk for the next
// boot to recover.
func (q *Queue[T]) Close() error {
	q.stopTicker()
	defer releaseDir(q.dir)

	q.mu.Lock()
	err := q.rotateLocked()
	closeErr := q.active.Close()
	q.mu.Unlock()
	if err != nil {
		q.log.Warn("wal: close rotate", "err", err)
	}

	q.FlushPending()
	return closeErr
}

// Dropped returns the number of segments dropped due to MaxSegments
// enforcement.
func (q *Queue[T]) Dropped() uint64 {
	return q.dropped.Load()
}
