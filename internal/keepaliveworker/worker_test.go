package keepaliveworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig(t *testing.T, server string) Config {
	t.Helper()
	auth := t.TempDir() + "/auth.json"
	if err := os.WriteFile(auth, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"local-auth-secret"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.Server = server
	c.Token = "worker-secret"
	c.AuthFile = auth
	c.PollInterval = 5 * time.Millisecond
	c.HeartbeatInterval = 5 * time.Millisecond
	c.BackoffMin = time.Millisecond
	c.BackoffMax = 5 * time.Millisecond
	c.RequestTimeout = time.Second
	return c
}

type runnerFunc func(context.Context, Task) (string, error)

func (f runnerFunc) Run(ctx context.Context, task Task) (string, error) { return f(ctx, task) }

func TestWorkerClaimsAndCompletesThroughAuthenticatedAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var claims atomic.Int32
	var got Completion
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer worker-secret" {
			t.Errorf("invalid authenticated request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/keepalive/worker/heartbeat":
			io.WriteString(w, `{"cancel":false}`)
		case "/api/keepalive/worker/claim":
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if payload["provider"] != "codex" || payload["model"] != "gpt-test" || payload["reasoning"] != "medium" {
				t.Errorf("claim payload: %#v", payload)
			}
			if claims.Add(1) == 1 {
				io.WriteString(w, `{"task":{"id":7,"incident_uuid":"incident-a","prompt":"inspect service","token":"task-secret","timeout_seconds":30}}`)
			} else {
				io.WriteString(w, `{"task":null}`)
			}
		case "/api/keepalive/worker/complete":
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"accepted":true}`)
			cancel()
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := testConfig(t, server.URL)
	c.Model = "gpt-test"
	worker, err := New(c, runnerFunc(func(_ context.Context, task Task) (string, error) {
		if task.ID != 7 || task.Prompt != "inspect service" || task.Token != "task-secret" {
			t.Errorf("wrong task: %#v", task)
		}
		return "Diagnosed and repaired.", nil
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got.TaskID != 7 || got.Token != "task-secret" || got.Result != "Diagnosed and repaired." || got.Error != "" {
		t.Fatalf("completion: %#v", got)
	}
}

func TestServerCancellationStopsRunner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var running atomic.Bool
	var stopped atomic.Bool
	var got Completion
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/keepalive/worker/claim":
			io.WriteString(w, `{"task":{"id":9,"prompt":"inspect","token":"lease","timeout_seconds":30}}`)
		case "/api/keepalive/worker/heartbeat":
			json.NewEncoder(w).Encode(map[string]bool{"cancel": running.Load()})
		case "/api/keepalive/worker/complete":
			json.NewDecoder(r.Body).Decode(&got)
			io.WriteString(w, `{}`)
			cancel()
		}
	}))
	defer server.Close()
	worker, err := New(testConfig(t, server.URL), runnerFunc(func(ctx context.Context, _ Task) (string, error) {
		running.Store(true)
		<-ctx.Done()
		stopped.Store(true)
		return "partial", ctx.Err()
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() || !strings.Contains(got.Error, "cancel") {
		t.Fatalf("cancellation did not stop runner: stopped=%v completion=%#v", stopped.Load(), got)
	}
}

func TestCompletionRetriesWithoutRunningTaskTwiceAndRedactsSecrets(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var runs, completes atomic.Int32
	var got Completion
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/keepalive/worker/heartbeat":
			io.WriteString(w, `{"cancel":false}`)
		case "/api/keepalive/worker/claim":
			io.WriteString(w, `{"task":{"id":12,"prompt":"inspect","token":"task-secret","timeout_seconds":30}}`)
		case "/api/keepalive/worker/complete":
			if completes.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			json.NewDecoder(r.Body).Decode(&got)
			io.WriteString(w, `{}`)
			cancel()
		}
	}))
	defer server.Close()
	worker, err := New(testConfig(t, server.URL), runnerFunc(func(context.Context, Task) (string, error) {
		runs.Add(1)
		return strings.Repeat("x", 70000) + "worker-secret task-secret", errors.New("failed task-secret worker-secret")
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != 1 || completes.Load() != 2 {
		t.Fatalf("runs=%d completions=%d", runs.Load(), completes.Load())
	}
	if len(got.Result) > 32768 || strings.Contains(got.Error, "secret") || strings.Contains(got.Result, "secret") {
		t.Fatalf("unbounded or unredacted completion: result bytes=%d error=%q", len(got.Result), got.Error)
	}
}

func TestWorkerStopsOnRevokedTokenWithoutInvokingRunner(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	var runs atomic.Int32
	worker, err := New(testConfig(t, server.URL), runnerFunc(func(context.Context, Task) (string, error) { runs.Add(1); return "", nil }), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(context.Background()); err == nil {
		t.Fatal("revoked token accepted")
	}
	if runs.Load() != 0 {
		t.Fatal("unauthenticated task ran")
	}
}

func TestHTTP429RespectsRetryAfter(t *testing.T) {
	var claims atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			io.WriteString(w, `{"cancel":false}`)
			return
		}
		claims.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	worker, err := New(testConfig(t, server.URL), runnerFunc(func(context.Context, Task) (string, error) { t.Error("runner invoked"); return "", nil }), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if claims.Load() != 1 {
		t.Fatalf("429 retried too fast: %d claims", claims.Load())
	}
}

func TestConfigRejectsUnsafeInputAndMapsContainerLoopback(t *testing.T) {
	c := testConfig(t, "http://[::1]:8080")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.ContainerServer != "http://host.docker.internal:8080" {
		t.Fatalf("container URL = %q", c.ContainerServer)
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Server = "http://user:password@server" },
		func(c *Config) { c.Server = "file:///etc/passwd" },
		func(c *Config) { c.Server = "https://server/?token=oops" },
		func(c *Config) { c.Provider = "antigravity" },
		func(c *Config) { c.Image = "--privileged" },
		func(c *Config) { c.Token = "bad\ntoken" },
		func(c *Config) { c.AuthFile = t.TempDir() },
		func(c *Config) { c.TaskTimeout = 0 },
	} {
		bad := testConfig(t, "https://server.example")
		change(&bad)
		if err := bad.Validate(); err == nil {
			t.Fatal("unsafe config accepted")
		}
	}
}

func TestDockerInvocationKeepsCredentialsOutOfArgumentsAndUsesOnlyTaskMCP(t *testing.T) {
	c := testConfig(t, "http://localhost:8080")
	c.Model = "gpt-test"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	r := &DockerRunner{Config: c}
	args, env, err := r.Invocation(Task{ID: 1, Token: "task-secret", Prompt: "private prompt"}, "keepalive-test")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, value := range []string{"private prompt", "task-secret", "worker-secret", "local-auth-secret", "--privileged", "docker.sock"} {
		if strings.Contains(joined, value) {
			t.Errorf("unsafe Docker argument contains %q", value)
		}
	}
	for _, required := range []string{"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=1000:1000", "--network=bridge", "--ignore-user-config", "--ephemeral", "--ignore-rules", "features.shell_tool=false", "features.unified_exec=false", "web_search=\"disabled\"", "mcp_servers.keepalive.bearer_token_env_var=\"KEEPALIVE_TASK_TOKEN\"", "http://host.docker.internal:8080/api/keepalive/worker/mcp"} {
		if !strings.Contains(joined, required) {
			t.Errorf("missing hardening or MCP option %q", required)
		}
	}
	if !strings.Contains(joined, "/home/node/.codex:rw,noexec,nosuid,nodev") {
		t.Error("Codex home must be ephemeral and outside /tmp for official helper initialization")
	}
	if !reflect.DeepEqual(env, []string{"KEEPALIVE_TASK_TOKEN=task-secret"}) {
		t.Fatalf("container env: %#v", env)
	}
	if strings.Count(joined, "type=bind") != 1 || !strings.Contains(joined, "target=/run/keepalive/auth.json,readonly") {
		t.Fatalf("unexpected mounts: %s", joined)
	}
}

func TestHeartbeatLossCancelsRunningTask(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var running, stopped atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/keepalive/worker/claim":
			io.WriteString(w, `{"task":{"id":4,"prompt":"inspect","token":"lease","timeout_seconds":30}}`)
		case "/api/keepalive/worker/heartbeat":
			if running.Load() {
				w.WriteHeader(503)
			} else {
				io.WriteString(w, `{"cancel":false}`)
			}
		case "/api/keepalive/worker/complete":
			io.WriteString(w, `{}`)
			cancel()
		}
	}))
	defer server.Close()
	worker, err := New(testConfig(t, server.URL), runnerFunc(func(ctx context.Context, _ Task) (string, error) {
		running.Store(true)
		<-ctx.Done()
		stopped.Store(true)
		return "", ctx.Err()
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() {
		t.Fatal("heartbeat loss left task running")
	}
}

func TestRedirectCannotReceiveWorkerCredentials(t *testing.T) {
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1); w.WriteHeader(401) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer source.Close()
	c := testConfig(t, source.URL)
	worker, err := New(c, runnerFunc(func(context.Context, Task) (string, error) { t.Error("redirected task ran"); return "", nil }), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if forwarded.Load() != 0 {
		t.Fatal("worker followed an API redirect")
	}
}
