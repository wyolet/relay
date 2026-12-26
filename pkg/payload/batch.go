package payload

import (
	"context"
	"errors"
)

// ErrBatchUnsupported is returned by a BatchReader that fronts a backend which would search everything it holds for each record.
var ErrBatchUnsupported = errors.New("payload: backend cannot read several records at once")

// BatchReader reads several captured records in one call. Implemented by backends that look a record up by its request id.
type BatchReader interface {
	// GetBatch returns what is stored for requestIDs, keyed by request id; an id without a capture is absent.
	GetBatch(ctx context.Context, requestIDs []string) (map[string]BatchResult, error)
}

// BatchResult is one stored record. Err tells why its request body cannot be read back; Record then holds the rest.
type BatchResult struct {
	Record Record
	Err    error
}
