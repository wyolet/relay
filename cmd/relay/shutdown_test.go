package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wyolet/relay/internal/config"
	"github.com/wyolet/relay/jobq"
	"github.com/wyolet/relay/pkg/lifecycle"
)

func TestShutdownDrainsAfterHTTPTimeout(t *testing.T) {
	reg := lifecycle.New()
	settled := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(reg.TrackRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		<-release
		reg.PostFlight(func() { close(settled) })
	})))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	shutdown(&config.Config{ShutdownDeadlineS: 1}, nil, srv.Config, nil, func() { close(release) }, &jobq.Queue{}, reg)
	select {
	case <-settled:
	default:
		t.Fatal("shutdown returned before the disconnected handler settled")
	}
	if ctx.Err() != nil {
		t.Fatal("server failed to close the connection before the client deadline")
	}
	late := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(late, httptest.NewRequest(http.MethodGet, "/", nil))
	if late.Code != http.StatusServiceUnavailable {
		t.Fatalf("late request status = %d", late.Code)
	}
}
