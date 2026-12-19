package querysql

// Summary and time series select the same measures in the order read by
// scanner. ClickHouse supplies token sums inline and counts TTFT samples.
// Postgres leaves timing values NULL if no request reached an upstream
// and reads token sums in a second query. Its averages use trunc because
// casting to bigint alone rounds instead of truncating.

// PostgresColumns omits tokens, which are summed via jsonb_each_text.
const PostgresColumns = `
    count(*)::bigint                              AS requests,
    count(*) FILTER (WHERE status >= 400)::bigint                  AS error_count,
    count(*) FILTER (WHERE status >= 400 AND status < 500)::bigint AS errors_4xx,
    count(*) FILTER (WHERE status >= 500)::bigint                  AS errors_5xx,
    count(*) FILTER (WHERE status = 429)::bigint                   AS throttled,
    trunc(avg(duration_ms))::bigint               AS avg_ms,
    (percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms))::bigint  AS p50,
    (percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p95,
    (percentile_cont(0.99) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p99,
    max(duration_ms)                              AS max_ms,
    trunc(avg(upstream_response_start) / 1000)::bigint AS ttft_avg,
    (percentile_cont(0.5) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint  AS ttft_p50,
    (percentile_cont(0.95) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint AS ttft_p95,
    (percentile_cont(0.99) WITHIN GROUP (ORDER BY upstream_response_start / 1000) FILTER (WHERE upstream_response_start IS NOT NULL))::bigint AS ttft_p99,
    max(upstream_response_start / 1000)           AS ttft_max,
    COALESCE(sum(cost_nanos), 0)::bigint                  AS cost_nanos,
    count(*) FILTER (WHERE cost_nanos IS NULL)::bigint    AS unpriced,
    min(ts)                                       AS first_seen,
    max(ts) AS last_seen`

// ClickHouseColumns uses cost_nanos_sum so ClickHouse does not substitute
// a SELECT alias for the cost_nanos column inside countIf (error 184).
const ClickHouseColumns = `
    toInt64(count())                AS requests,
    toInt64(countIf(status >= 400))                  AS error_count,
    toInt64(countIf(status >= 400 AND status < 500)) AS errors_4xx,
    toInt64(countIf(status >= 500))                  AS errors_5xx,
    toInt64(countIf(status = 429))                   AS throttled,
    sumMap(tokens)                  AS tokens,
    toInt64(avg(duration_ms))           AS avg_ms,
    toInt64(quantile(0.5)(duration_ms)) AS p50,
    toInt64(quantile(0.95)(duration_ms)) AS p95,
    toInt64(quantile(0.99)(duration_ms)) AS p99,
    max(duration_ms)                AS max_ms,
    toInt64(countIf(upstream_response_start >= 0))                                  AS ttft_count,
    avgIf(upstream_response_start / 1000, upstream_response_start >= 0)             AS ttft_avg,
    quantileIf(0.5)(upstream_response_start / 1000, upstream_response_start >= 0)   AS ttft_p50,
    quantileIf(0.95)(upstream_response_start / 1000, upstream_response_start >= 0)  AS ttft_p95,
    quantileIf(0.99)(upstream_response_start / 1000, upstream_response_start >= 0)  AS ttft_p99,
    toInt64(maxIf(intDiv(upstream_response_start, 1000), upstream_response_start >= 0)) AS ttft_max,
    toInt64(sumIf(cost_nanos, cost_nanos >= 0)) AS cost_nanos_sum,
    toInt64(countIf(cost_nanos < 0))            AS unpriced,
    min(ts)                         AS first_seen,
    max(ts) AS last_seen`
