package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
)

// secretSegments are path leaves whose mere name marks the path as
// secret-bearing. Dropping the path (not just the value) keeps an audit row
// from becoming a map of where the credentials live.
var secretSegments = map[string]bool{
	"keyHash": true, "previousKeyHash": true, "value": true,
	"password": true, "passwordHash": true, "token": true, "secret": true,
}

// serverOwnedPaths are set by the server, not sent by the caller, so
// they differ on every update and say nothing about what an operator did.
var serverOwnedPaths = map[string]bool{
	"metadata.createdAt": true,
	"metadata.updatedAt": true,
	"metadata.dirty":     true,

	"metadata.resourceVersion": true,

	"status.lastUsedAt": true,
}

// AnyField is the field list for a whole-row write (create, delete), where
// naming individual paths says nothing the action doesn't.
const AnyField = "*"

// Changed attaches the JSON paths a write touched to the in-flight event.
// Secret-bearing paths are dropped here, so no call site has to remember
// to. No-op outside an audited request.
func Changed(ctx context.Context, fields []string) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	c := changeOf(fields)
	f.mu.Lock()
	f.change = c
	f.mu.Unlock()
}

// Counted attaches how many things the action reached to the in-flight event. No-op outside an audited request.
func Counted(ctx context.Context, counts map[string]int64) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.counts = counts
	f.mu.Unlock()
}

func changeOf(fields []string) *Change {
	kept := make([]string, 0, len(fields))
	for _, p := range fields {
		if p == "" || secretSegments[leafOf(p)] {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return &Change{}
	}
	return &Change{Fields: kept}
}

// Row is one change a bulk write made.
type Row struct {
	Action   string
	Resource Resource
	Status   string // empty = StatusAllowed
	Fields   []string
	// Code is the HTTP status the row records; 0 takes the request's. A request that failed part-way sets it on the changes that did happen.
	Code int
}

// RecordEach replaces the request's single row with one per change: a bulk
// write (apply) makes many changes in one request, and each is its own
// audited action. No-op outside an audited request.
func RecordEach(ctx context.Context, rows []Row) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.each = rows
	f.mu.Unlock()
}

// RecordExtra adds a row beside the request's own, for a write a handler makes on the way to recording something else: a sign-in that links an account is still recorded as the login. No-op outside an audited request.
func RecordExtra(ctx context.Context, row Row) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.extra = append(f.extra, row)
	f.mu.Unlock()
}

// RecordOnly replaces every row the request would record, a Discard included, with rows: a dry run that reached outside relay is recorded as that alone. No-op outside an audited request.
func RecordOnly(ctx context.Context, rows []Row) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.discard, f.each, f.extra = false, rows, nil
	f.mu.Unlock()
}

// Discard drops the request's row: a dry run changes nothing, and its
// authorization pass would otherwise read as the writes it only planned.
func Discard(ctx context.Context) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.discard = true
	f.mu.Unlock()
}

// DiffFields lists the JSON paths that differ between two entity values,
// one level under each top-level object ("metadata.displayName",
// "spec.enabled"). One level is enough to say what an operator edited
// without reconstructing the value.
func DiffFields(existing, incoming any) []string {
	a, b := objectOf(existing), objectOf(incoming)
	seen := map[string]bool{}
	var out []string
	for _, top := range union(a, b) {
		sub, subOK := nestedObject(a[top]), nestedObject(b[top])
		if sub == nil && subOK == nil {
			if !bytes.Equal(a[top], b[top]) && !seen[top] {
				seen[top] = true
				out = append(out, top)
			}
			continue
		}
		for _, k := range union(sub, subOK) {
			if bytes.Equal(sub[k], subOK[k]) {
				continue
			}
			p := top + "." + k
			if serverOwnedPaths[p] {
				continue
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Record writes an event for a handler that never calls Authorize (login,
// logout). actorOverride replaces the middleware's actor — a failed login
// has no session to identify the caller, only the attempted username.
func Record(ctx context.Context, action string, res Resource, status string, actorOverride ...Actor) {
	f := fromContext(ctx)
	if f == nil {
		return
	}
	f.mu.Lock()
	f.forced = &decision{Action: action, Resource: res, Status: status}
	if len(actorOverride) > 0 {
		ip := f.actor.IP
		f.actor = actorOverride[0]
		if f.actor.IP == "" {
			f.actor.IP = ip
		}
	}
	f.mu.Unlock()
}

func leafOf(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// objectOf marshals v and re-reads it as a shallow map of raw values, so
// comparison is over encoded JSON rather than Go types.
func objectOf(v any) map[string]json.RawMessage {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func nestedObject(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func union(a, b map[string]json.RawMessage) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, m := range []map[string]json.RawMessage{a, b} {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}
