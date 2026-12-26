package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
)

func Example_summaryBySession() {
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"rows":[
			{"group":{"lane_account_id":"01a1f3c2-7b1e-7d44-8a90-52c6b1f0e911","session_id":"chat"},"requests":2},
			{"group":{"lane_account_id":"01a1f3c2-7b1e-7d45-8a90-52c6b1f0e911","session_id":"chat"},"requests":2}]}`)
	}))
	defer control.Close()

	runSummary([]string{"--url", control.URL, "--by", "session_id"})
	// Output:
	// LANE_ACCOUNT_ID                       SESSION_ID  REQS  ERRORS  IN  OUT  CACHE_RD  AVG_MS  P50  P95  P99
	// 01a1f3c2-7b1e-7d44-8a90-52c6b1f0e911  chat        2     0       0   0    0         0       0    0    0
	// 01a1f3c2-7b1e-7d45-8a90-52c6b1f0e911  chat        2     0       0   0    0         0       0    0    0
}
