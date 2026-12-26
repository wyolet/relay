//go:build integration

package clickhouse

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/wyolet/relay/pkg/payload"
	"github.com/wyolet/relay/pkg/payload/sessiontest"
)

// A session of every shape, stored in pieces: each body comes back byte for byte, a cut request as cut, and the second turn, erased, not at all.
func TestIntegration_SessionsOfEveryShape(t *testing.T) {
	dsn, _ := throwawayDatabase(t)
	start := time.Now().UTC().Truncate(time.Microsecond)
	var stored []payload.Record
	for name, session := range sessiontest.All(t) {
		for i, turn := range session.Turns {
			rec := payload.Record{
				RequestID: fmt.Sprintf("%s-%d", name, i+1), Timestamp: start.Add(time.Duration(i) * time.Second), ProjectID: "p-1", PrincipalID: "kept",
				RequestBody: turn.Request, ResponseBody: turn.Answer(),
			}
			if i == 1 {
				rec.PrincipalID = "erased"
			}
			stored = append(stored, rec)
			if i == 0 {
				rec.RequestID, rec.RequestBody, rec.RequestTruncated = rec.RequestID+"-cut", turn.Request[:200], true
				stored = append(stored, rec)
			}
		}
	}
	writeDedup(t, dsn, stored)
	rdr := openReader(t, dsn)
	assertReadsBack(t, rdr, stored)

	if _, err := rdr.Erase(context.Background(), payload.EraseFilter{PrincipalID: "erased"}); err != nil {
		t.Fatalf("Erase: %v", err)
	}
	ids := make([]string, len(stored))
	for i, rec := range stored {
		ids[i] = rec.RequestID
	}
	got, err := rdr.GetBatch(context.Background(), ids)
	if err != nil {
		t.Fatalf("GetBatch: %v", err)
	}
	for _, rec := range stored {
		found, ok := got[rec.RequestID]
		switch {
		case ok != (rec.PrincipalID == "kept"):
			t.Errorf("%s of %s: found %v", rec.RequestID, rec.PrincipalID, ok)
		case ok && found.Err != nil:
			t.Errorf("%s: %v", rec.RequestID, found.Err)
		case ok:
			assertSameRecord(t, found.Record, rec)
		}
	}
}
