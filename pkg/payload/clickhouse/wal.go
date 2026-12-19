// Package clickhouse provides a ClickHouse-backed implementation of
// payload.Sink, payload.Reader, and payload.Closer — the "text bodies in
// ClickHouse" backend for the Logs view. Metadata + bodies live in one
// MergeTree table (bodies as ZSTD String columns); List projects only the
// metadata columns, Get fetches the body columns by request_id.
//
// Durability comes from a WAL-segment queue (pkg/wal): records append to an
// active segment; full segments rotate and flush to ClickHouse; a segment is
// deleted only after CH confirms the insert; leftover segments are drained on
// boot. Rotation also triggers on a byte threshold — payload bodies are
// MB-scale, so a line-count cap alone would let a segment grow to gigabytes.
//
// Out of scope: schema migrations (IF NOT EXISTS), dedup of replayed segments
// (idempotency is the caller's concern), multi-node coordination (each pod
// runs its own WAL in its own directory).
package clickhouse

import (
	"log/slog"

	"github.com/wyolet/relay/pkg/payload"
	"github.com/wyolet/relay/pkg/wal"
)

// Use one Builder per controller so successive sinks can share its WAL.
type Builder struct{ stream wal.Stream[payload.Record] }

func walConfig(cfg Config, log *slog.Logger) wal.Config {
	return wal.Config{
		Dir:           cfg.WALDir,
		MaxLines:      cfg.MaxLines,
		MaxBytes:      cfg.MaxBytes,
		FlushInterval: cfg.FlushInterval,
		MaxSegments:   cfg.MaxSegments,
		// Bodies are MB-scale: decoding and inserting a whole tick's worth at
		// once spikes heap and CPU on a busy pod.
		FlushOnRotate: true,
		// One segment at a time: the dedup path's written-pieces set is not
		// synchronized, and each concurrent flush would hold a decoded segment.
		FlushWorkers: 1,
		Kind:         "payload",
		Logger:       log,
	}
}
