package inference

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// forwardWatch gives up on a forward whose request body stops moving before its end: an upstream that neither answers nor reads holds the transport's write (and, over HTTP/2, a writer parked on flow control) for good, and a client that leaves mid-upload goes unnoticed while nothing reads its connection. Once the body is read to its end the server's own read of the connection notices a departing client, so the watch ends there. A pending read of the client is left to its idle deadline, which answers 408. With none pending the upstream took nothing for an idle period, but the client may have stopped too: it gets one more idle period to show a byte, so a client that stopped sending is answered 408 whichever stall shows first.
type forwardWatch struct {
	body   *scannedBody
	idle   time.Duration
	done   chan struct{}
	exited chan struct{}
	once   sync.Once

	mu    sync.Mutex
	abort func() // closes the upstream response under the handler's read, once the call returned
	gone  bool
}

// watchForward checks every idle that the body moved; on a stall it refuses the body (so the call reports the stall, and post-flight records it), cancels the forward and aborts a response already in hand. idle <= 0 watches nothing.
func watchForward(body *scannedBody, idle time.Duration, cancel func()) *forwardWatch {
	fw := &forwardWatch{body: body, idle: idle, done: make(chan struct{}), exited: make(chan struct{})}
	if idle <= 0 {
		close(fw.exited)
		return fw
	}
	go func() {
		defer close(fw.exited)
		tick := time.NewTicker(idle)
		defer tick.Stop()
		last := body.total.Load()
		for {
			select {
			case <-fw.done:
				return
			case <-tick.C:
			}
			select {
			case <-fw.done: // a tick delivered with the stop must not refuse a finished forward
				return
			default:
			}
			total, progress := body.progress(last, idle)
			switch progress {
			case bodySettled:
				return
			case bodyMoving:
				last = total
				continue
			case bodyClientSilent:
				_ = body.refuse(errClientStalled)
			case bodyUnread:
				stalled := fw.stalledSide()
				body.endCheck(stalled)
				if stalled == nil {
					return
				}
			}
			cancel()
			fw.mu.Lock()
			fw.gone = true
			abort := fw.abort
			fw.mu.Unlock()
			if abort != nil {
				abort()
			}
			return
		}
	}()
	return fw
}

// stalledSide checks the client of a body the forward stopped reading and returns the refusal that names the side that stalled, or nil when the forward finished meanwhile. A connection that takes no deadline is given up on after twice the idle period.
func (fw *forwardWatch) stalledSide() *bodyError {
	checked := make(chan *bodyError, 1)
	go func() { checked <- fw.body.checkClient() }()
	giveUp := time.NewTimer(2 * fw.idle)
	defer giveUp.Stop()
	stalled := errClientStalled
	select {
	case <-fw.done:
	case stalled = <-checked:
	case <-giveUp.C:
	}
	select {
	case <-fw.done:
		return nil
	default:
		return stalled
	}
}

// track hands the watch the abort for the upstream response; it reports false when the stall came first, and then aborts itself.
func (fw *forwardWatch) track(abort func()) bool {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.gone {
		if abort != nil {
			abort()
		}
		return false
	}
	fw.abort = abort
	return true
}

// stop ends the watch and waits for it, so no refusal is recorded after it returns.
func (fw *forwardWatch) stop() {
	fw.once.Do(func() { close(fw.done) })
	<-fw.exited
}

// forwardContext carries ctx's values and its cancellation, the latter only once a pending read of the client has its outcome recorded. The server cancels a request before the read that failed returns, and a forward ended by that alone would be answered as an upstream failure.
func forwardContext(ctx context.Context, body *scannedBody) (context.Context, context.CancelFunc) {
	fwd, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		body.awaitRead()
		cancel()
	})
	return fwd, func() {
		stop()
		cancel()
	}
}

// markConnection closes the client's connection after the response unless its request body was read to the end: a remainder left on the wire would be parsed as the next request. It also keeps the HTTP/1 server from draining the body under the transport's own reads when the answer is written first; after the handler returns the server cuts any such read short, and later reads fail without touching the connection.
func markConnection(w http.ResponseWriter, body *scannedBody) {
	if body != nil && body.drained.Load() {
		w.Header().Del("Connection")
		return
	}
	w.Header().Set("Connection", "close")
}
