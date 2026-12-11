package keepalive

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type originBudget struct {
	next, until time.Time
	failures    int
	slots       chan struct{}
	watches     chan struct{}
}
type guardedResponse struct {
	body    []byte
	elapsed time.Duration
}
type cachedResponse struct {
	response guardedResponse
	expires  time.Time
}

// RequestGuard is shared by monitors and agents. Upstream latency is measured
// after waiting for our own rate limiter, never including local queueing time.
type RequestGuard struct {
	mu          sync.Mutex
	origins     map[string]*originBudget
	cache       map[string]cachedResponse
	requests    singleflight.Group
	interval    time.Duration
	concurrency int
}

func NewRequestGuard(interval time.Duration, concurrency int) *RequestGuard {
	if concurrency < 1 {
		concurrency = 1
	}
	return &RequestGuard{origins: map[string]*originBudget{}, cache: map[string]cachedResponse{}, interval: interval, concurrency: concurrency}
}
func (g *RequestGuard) Clear() { g.mu.Lock(); g.cache = map[string]cachedResponse{}; g.mu.Unlock() }
func (g *RequestGuard) Do(ctx context.Context, client *http.Client, method, endpoint string, body []byte, ttl time.Duration) ([]byte, error) {
	data, _, err := g.DoTimed(ctx, client, method, endpoint, body, ttl)
	return data, err
}
func (g *RequestGuard) DoTimed(ctx context.Context, client *http.Client, method, endpoint string, body []byte, ttl time.Duration) ([]byte, time.Duration, error) {
	if client.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, client.Timeout)
		defer cancel()
	}
	if method != "GET" {
		r, err := g.do(ctx, client, method, endpoint, body)
		return r.body, r.elapsed, err
	}
	key := method + " " + endpoint
	g.mu.Lock()
	cached, ok := g.cache[key]
	g.mu.Unlock()
	if ttl > 0 && ok && time.Now().Before(cached.expires) {
		return append([]byte(nil), cached.response.body...), cached.response.elapsed, nil
	}
	ch := g.requests.DoChan(key, func() (interface{}, error) {
		g.mu.Lock()
		cached, ok := g.cache[key]
		g.mu.Unlock()
		if ttl > 0 && ok && time.Now().Before(cached.expires) {
			return cached.response, nil
		}
		result, err := g.do(ctx, client, method, endpoint, body)
		if err == nil && ttl > 0 {
			g.mu.Lock()
			if len(g.cache) > 1024 {
				g.cache = map[string]cachedResponse{}
			}
			g.cache[key] = cachedResponse{result, time.Now().Add(ttl)}
			g.mu.Unlock()
		}
		return result, err
	})
	select {
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return nil, 0, result.Err
		}
		r := result.Val.(guardedResponse)
		return append([]byte(nil), r.body...), r.elapsed, nil
	}
}
func (g *RequestGuard) acquire(ctx context.Context, endpoint string, watch bool) (*originBudget, func(), error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid endpoint")
	}
	origin := u.Scheme + "://" + u.Host
	g.mu.Lock()
	b := g.origins[origin]
	if b == nil {
		b = &originBudget{slots: make(chan struct{}, g.concurrency), watches: make(chan struct{}, 20)}
		g.origins[origin] = b
	}
	g.mu.Unlock()
	slots := b.slots
	if watch {
		slots = b.watches
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	release := func() { <-slots }
	g.mu.Lock()
	if time.Now().Before(b.until) {
		until := b.until
		g.mu.Unlock()
		release()
		return nil, nil, fmt.Errorf("upstream backoff until %s", until.UTC().Format(time.RFC3339))
	}
	when := b.next
	if when.Before(time.Now()) {
		when = time.Now()
	}
	b.next = when.Add(g.interval)
	g.mu.Unlock()
	if delay := time.Until(when); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			release()
			return nil, nil, ctx.Err()
		}
	}
	g.mu.Lock()
	blocked := time.Now().Before(b.until)
	g.mu.Unlock()
	if blocked {
		release()
		return nil, nil, fmt.Errorf("upstream backoff active")
	}
	return b, release, nil
}
func (g *RequestGuard) do(ctx context.Context, client *http.Client, method, endpoint string, body []byte) (guardedResponse, error) {
	b, release, err := g.acquire(ctx, endpoint, false)
	if err != nil {
		return guardedResponse{}, err
	}
	defer release()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return guardedResponse{}, fmt.Errorf("invalid request")
	}
	if body != nil {
		ct := "application/json"
		if method == "PATCH" {
			ct = "application/strategic-merge-patch+json"
		}
		req.Header.Set("Content-Type", ct)
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		g.failed(b, 0, "")
		return guardedResponse{}, fmt.Errorf("upstream request failed (%T)", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil {
		return guardedResponse{}, fmt.Errorf("upstream response read failed")
	}
	if len(raw) > 2<<20 {
		return guardedResponse{}, fmt.Errorf("upstream response exceeds 2 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		g.failed(b, resp.StatusCode, resp.Header.Get("Retry-After"))
		return guardedResponse{}, fmt.Errorf("upstream HTTP %d", resp.StatusCode)
	}
	g.mu.Lock()
	if b.failures > 0 {
		b.failures--
	}
	g.mu.Unlock()
	return guardedResponse{raw, time.Since(started)}, nil
}
func (g *RequestGuard) failed(b *originBudget, status int, retry string) {
	if status != 0 && status != 429 && status < 500 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if b.failures < 6 {
		b.failures++
	}
	delay := time.Duration(1<<b.failures) * time.Second
	if seconds, err := strconv.Atoi(retry); err == nil && seconds > 0 {
		delay = time.Duration(seconds) * time.Second
	} else if date, err := http.ParseTime(retry); err == nil && time.Until(date) > delay {
		delay = time.Until(date)
	}
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	b.until = time.Now().Add(delay)
}

// OpenWatch shares request start-rate and 429 backoff with diagnostic reads.
// Streams have a separate bounded pool so long-lived watches cannot consume
// the short-request slots needed for diagnosis, repairs and verification.
func (g *RequestGuard) OpenWatch(ctx context.Context, client *http.Client, endpoint string) (*http.Response, error) {
	b, release, err := g.acquire(ctx, endpoint, true)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		release()
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		release()
		g.failed(b, 0, "")
		return nil, fmt.Errorf("watch transport unavailable")
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		release()
		g.failed(b, resp.StatusCode, resp.Header.Get("Retry-After"))
		return nil, fmt.Errorf("watch HTTP %d", resp.StatusCode)
	}
	resp.Body = &guardedBody{ReadCloser: resp.Body, release: release}
	return resp, nil
}

type guardedBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *guardedBody) Close() error { err := b.ReadCloser.Close(); b.once.Do(b.release); return err }
