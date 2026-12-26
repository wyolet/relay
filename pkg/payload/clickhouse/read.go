package clickhouse

import (
	"context"
	"fmt"
	"slices"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/wyolet/relay/pkg/payload"
	"github.com/wyolet/relay/pkg/payload/dedup"
)

// Get returns the captured record (bodies included) for one request id.
// Returns payload.ErrNotFound when there is none.
func (s *Reader) Get(ctx context.Context, requestID string) (payload.Record, error) {
	found, err := s.GetBatch(ctx, []string{requestID})
	if err != nil {
		return payload.Record{}, err
	}
	r, ok := found[requestID]
	switch {
	case !ok:
		return payload.Record{}, payload.ErrNotFound
	case r.Err != nil:
		return payload.Record{}, r.Err
	}
	return r.Record, nil
}

// GetBatch returns the captured records of requestIDs, keyed by request id.
// The newest row wins if an id was somehow reused. Rows written in dedup
// mode are tried first, then whole-body rows, so switching modes loses no
// history.
func (s *Reader) GetBatch(ctx context.Context, requestIDs []string) (map[string]payload.BatchResult, error) {
	if len(requestIDs) == 0 {
		return map[string]payload.BatchResult{}, nil
	}
	found, err := s.getDedup(ctx, requestIDs)
	if err != nil {
		return nil, err
	}
	rest := slices.DeleteFunc(slices.Clone(requestIDs), func(id string) bool {
		_, ok := found[id]
		return ok
	})
	if len(rest) == 0 {
		return found, nil
	}
	if err := s.addWhole(ctx, rest, found); err != nil {
		return nil, err
	}
	return found, nil
}

// idSet binds ids as the right side of IN.
func idSet(ids []string) clickhouse.GroupSet {
	set := clickhouse.GroupSet{Value: make([]any, len(ids))}
	for i, id := range ids {
		set.Value[i] = id
	}
	return set
}

func (s *Reader) addWhole(ctx context.Context, requestIDs []string, found map[string]payload.BatchResult) error {
	rows, err := s.conn.Query(ctx,
		"SELECT request_id, ts, request_body, response_body, request_truncated, response_truncated, project_id, principal_id, relay_key_hash FROM "+
			chTable+" WHERE request_id IN ? ORDER BY ts DESC LIMIT 1 BY request_id",
		idSet(requestIDs))
	if err != nil {
		return fmt.Errorf("payload/clickhouse: get query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			r                   payload.Record
			reqTrunc, respTrunc uint8
			reqBody, respBody   string
		)
		if err := rows.Scan(
			&r.RequestID, &r.Timestamp, &reqBody, &respBody, &reqTrunc, &respTrunc,
			&r.ProjectID, &r.PrincipalID, &r.RelayKeyHash,
		); err != nil {
			return fmt.Errorf("payload/clickhouse: scan get row: %w", err)
		}
		r.RequestTruncated = reqTrunc == 1
		r.ResponseTruncated = respTrunc == 1
		if reqBody != "" {
			r.RequestBody = []byte(reqBody)
		}
		if respBody != "" {
			r.ResponseBody = []byte(respBody)
		}
		found[r.RequestID] = payload.BatchResult{Record: r}
	}
	return rows.Err()
}

// dedupRow is a payload_requests row whose request body is still in pieces.
type dedupRow struct {
	record   payload.Record
	skeleton string
	digest   string
	fields   []dedup.Field
	err      error
}

// getDedup reads payload_requests rows and rebuilds their request bodies
// from payload_pieces. A missing piece or a body that does not match its
// row's digest is that record's error, never a partial or altered body.
func (s *Reader) getDedup(ctx context.Context, requestIDs []string) (map[string]payload.BatchResult, error) {
	rows, err := s.dedupRows(ctx, requestIDs)
	if err != nil || len(rows) == 0 {
		return map[string]payload.BatchResult{}, err
	}
	pieces, err := s.fetchPieces(ctx, requestIDs)
	if err != nil {
		return nil, err
	}
	found := make(map[string]payload.BatchResult, len(rows))
	for _, row := range rows {
		r, err := row.rebuild(pieces)
		if err != nil {
			s.log.Error("payload/clickhouse: rebuild request body", "request_id", row.record.RequestID, "err", err)
		}
		found[row.record.RequestID] = payload.BatchResult{Record: r, Err: err}
	}
	return found, nil
}

func (s *Reader) dedupRows(ctx context.Context, requestIDs []string) ([]dedupRow, error) {
	rows, err := s.conn.Query(ctx,
		"SELECT request_id, ts, skeleton, field_names, field_is_array, field_offsets, field_counts, hashes, request_sha256, response_body, request_truncated, response_truncated, project_id, principal_id, relay_key_hash FROM "+
			requestsTable+" WHERE request_id IN ? ORDER BY ts DESC LIMIT 1 BY request_id",
		idSet(requestIDs))
	if err != nil {
		return nil, fmt.Errorf("payload/clickhouse: get %s query: %w", requestsTable, err)
	}
	defer rows.Close()

	var out []dedupRow
	for rows.Next() {
		var (
			row                 dedupRow
			respBody            string
			names, hashes       []string
			isArray             []uint8
			offsets, counts     []uint32
			reqTrunc, respTrunc uint8
		)
		r := &row.record
		if err := rows.Scan(
			&r.RequestID, &r.Timestamp, &row.skeleton, &names, &isArray, &offsets, &counts, &hashes,
			&row.digest, &respBody, &reqTrunc, &respTrunc, &r.ProjectID, &r.PrincipalID, &r.RelayKeyHash,
		); err != nil {
			return nil, fmt.Errorf("payload/clickhouse: scan %s row: %w", requestsTable, err)
		}
		r.RequestTruncated = reqTrunc == 1
		r.ResponseTruncated = respTrunc == 1
		if respBody != "" {
			r.ResponseBody = []byte(respBody)
		}
		row.fields, row.err = fieldsFromColumns(names, isArray, offsets, counts, hashes)
		out = append(out, row)
	}
	return out, rows.Err()
}

// rebuild returns the record without its request body when that cannot be rebuilt.
func (row dedupRow) rebuild(pieces map[pieceKey][]byte) (payload.Record, error) {
	r := row.record
	if row.err != nil {
		return r, row.err
	}
	body, err := dedup.Rebuild([]byte(row.skeleton), row.fields, func(h dedup.Hash) ([]byte, bool) {
		b, ok := pieces[pieceKey{r.ProjectID, h}]
		return b, ok
	})
	if err != nil {
		return r, fmt.Errorf("payload/clickhouse: rebuild request body: %w", err)
	}
	if !bodyMatchesDigest(body, row.digest) {
		return r, fmt.Errorf("%w: request %s", payload.ErrIntegrity, r.RequestID)
	}
	if len(body) > 0 {
		r.RequestBody = body
	}
	return r, nil
}

// fetchPieces loads the pieces of the rows dedupRows reads, each from its
// row's project only. The hash lists are read server-side so the query text
// stays small however many pieces the bodies have.
func (s *Reader) fetchPieces(ctx context.Context, requestIDs []string) (map[pieceKey][]byte, error) {
	rows, err := s.conn.Query(ctx,
		"SELECT project_id, hash, any(body) FROM "+piecesTable+" WHERE (project_id, hash) IN (SELECT project_id, arrayJoin(hashes) FROM (SELECT project_id, hashes FROM "+
			requestsTable+" WHERE request_id IN ? ORDER BY ts DESC LIMIT 1 BY request_id)) GROUP BY project_id, hash",
		idSet(requestIDs))
	if err != nil {
		return nil, fmt.Errorf("payload/clickhouse: get %s query: %w", piecesTable, err)
	}
	defer rows.Close()
	pieces := map[pieceKey][]byte{}
	for rows.Next() {
		var (
			key  pieceKey
			body string
		)
		if err := rows.Scan(&key.project, &key.hash, &body); err != nil {
			return nil, fmt.Errorf("payload/clickhouse: scan %s row: %w", piecesTable, err)
		}
		pieces[key] = []byte(body)
	}
	return pieces, rows.Err()
}
