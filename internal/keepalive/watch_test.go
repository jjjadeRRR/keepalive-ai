package keepalive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWatchesDoNotStarveDiagnostics(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/watch") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	guard := NewRequestGuard(time.Millisecond, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, err := guard.OpenWatch(ctx, server.Client(), server.URL+"/watch/one")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Body.Close()
	second, err := guard.OpenWatch(ctx, server.Client(), server.URL+"/watch/two")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Body.Close()
	queryCtx, queryCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer queryCancel()
	result, err := guard.Do(queryCtx, server.Client(), "GET", server.URL+"/diagnostics", nil, 0)
	if err != nil || string(result) != "ok" {
		t.Fatalf("live watches blocked short requests: %s %v", result, err)
	}
}

func TestGuardBoundsTimeWaitingForASlot(t *testing.T) {
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- struct{}{}; <-r.Context().Done() }))
	defer server.Close()
	guard := NewRequestGuard(time.Millisecond, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go guard.Do(ctx, server.Client(), "GET", server.URL+"/slow", nil, 0)
	<-entered
	client := &http.Client{Timeout: 50 * time.Millisecond}
	start := time.Now()
	_, err := guard.Do(context.Background(), client, "GET", server.URL+"/waiting", nil, 0)
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("queue time was unbounded: %v %s", err, time.Since(start))
	}
}
