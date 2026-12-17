package postgres

// errorSelectSQL counts errors and their status-class split, matching usage.SummaryRow's invariant (any status >= 500 is 5xx; 429 is throttled).
const errorSelectSQL = `
    count(*) FILTER (WHERE status >= 400)::bigint                  AS error_count,
    count(*) FILTER (WHERE status >= 400 AND status < 500)::bigint AS errors_4xx,
    count(*) FILTER (WHERE status >= 500)::bigint                  AS errors_5xx,
    count(*) FILTER (WHERE status = 429)::bigint                   AS throttled`

// ungroupedHaving replaces GROUP BY when rows aren't split by a dimension: an aggregate without GROUP BY returns one row (NULL min/max) over an empty set, and this drops it so no events means no rows.
const ungroupedHaving = "HAVING count(*) > 0"

// ttftSelectSQL aggregates TTFT (upstream_response_start µs → ms) over rows
// that have upstream timing (column is NULL when the request never reached
// upstream — aggregates skip NULLs; FILTER keeps percentile_cont consistent).
// All columns are NULL when no row in the group qualifies.
// Every average here and in Summary/TimeSeries is trunc()ed because ::bigint rounds while Go and ClickHouse truncate; TTFT averages raw µs before dividing, as ClickHouse does.
const ttftSelectSQL = `
    trunc(avg(upstream_response_start) / 1000)::bigint AS ttft_avg,
    (percentile_cont(0.5) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint  AS ttft_p50,
    (percentile_cont(0.95) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint AS ttft_p95,
    (percentile_cont(0.99) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint AS ttft_p99,
    max(upstream_response_start / 1000)           AS ttft_max`

// costSelectSQL sums emit-time cost over priced rows only (cost_nanos NULL
// = unpriced) and counts the unpriced ones — a cost total must say how
// complete it is rather than fold unpriced rows in as silent zeros.
const costSelectSQL = `
    COALESCE(sum(cost_nanos), 0)::bigint                  AS cost_nanos,
    count(*) FILTER (WHERE cost_nanos IS NULL)::bigint    AS unpriced`

// Both projections must match the scan order in querysql.
const aggregateColumns = `
    count(*)::bigint                              AS requests,
    ` + errorSelectSQL + `,
    trunc(avg(duration_ms))::bigint               AS avg_ms,
    (percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms))::bigint  AS p50,
    (percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p95,
    (percentile_cont(0.99) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p99,
    max(duration_ms)                              AS max_ms,
    ` + ttftSelectSQL + `,
    ` + costSelectSQL + `,
    min(ts)                                       AS first_seen,
    max(ts) AS last_seen`
