//go:build integration

package clickhouse

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/payload"
)

// Records of two projects that share messages, whole-body rows from before dedup and unknown ids, read in one call.
func TestIntegration_GetBatch(t *testing.T) {
	dsn, _ := throwawayDatabase(t)
	start := time.Now().UTC().Truncate(time.Microsecond)
	want := map[string]payload.Record{}
	var dedupRows []payload.Record
	for _, rec := range conversationRecords(start) {
		dedupRows = append(dedupRows, rec)
		rec.RequestID, rec.ProjectID = "p2-"+rec.RequestID, "p-2"
		dedupRows = append(dedupRows, rec)
	}
	writeDedup(t, dsn, dedupRows)
	whole := chatRecord("whole-1", "p-1", "u-1", start, `{"role":"user","content":"old"}`)
	reused := chatRecord("whole-2", "p-1", "u-1", start, `{"role":"user","content":"first"}`)
	newest := chatRecord("whole-2", "p-1", "u-1", start.Add(time.Second), `{"role":"user","content":"second"}`)
	s, err := New(Config{DSN: dsn, WALDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writeAll(t, s, []payload.Record{newest, whole, reused})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	asked := []string{"unknown", "whole-1", "whole-2"}
	want["whole-1"], want["whole-2"] = whole, newest
	for i, rec := range dedupRows {
		if i%3 != 0 { // the rest is stored and not asked for
			asked = append(asked, rec.RequestID)
			want[rec.RequestID] = rec
		}
	}
	rdr := openReader(t, dsn)
	got, err := rdr.GetBatch(context.Background(), asked)
	if err != nil {
		t.Fatalf("GetBatch: %v", err)
	}
	if diff := cmp.Diff(slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got))); diff != "" {
		t.Fatalf("ids (-want +got):\n%s", diff)
	}
	for id, rec := range want {
		if got[id].Err != nil {
			t.Fatalf("%s: %v", id, got[id].Err)
		}
		assertSameRecord(t, got[id].Record, rec)
	}
	if none, err := rdr.GetBatch(context.Background(), nil); err != nil || len(none) != 0 {
		t.Errorf("GetBatch of no ids = %v, %v", none, err)
	}
}
