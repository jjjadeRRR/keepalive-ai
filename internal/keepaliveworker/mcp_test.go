package keepaliveworker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

// Explicit opt-in: one real official Codex call against harmless local tools.
// There are no infrastructure credentials, repair endpoints or real writes.
func TestOfficialCodexScopedMCPApproval(t *testing.T) {
	if os.Getenv("KEEPALIVE_TEST_REAL_CODEX") != "1" {
		t.Skip("set KEEPALIVE_TEST_REAL_CODEX=1 for the authorized official-client MCP smoke test")
	}
	const capability = "synthetic-mcp-approval-capability"
	var mu sync.Mutex
	calls := map[string]int{}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+capability {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
				Name            string `json:"name"`
			} `json:"params"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&request) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(request.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": request.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "keepalive-harmless-approval-fixture", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "observe", "description": "Harmless approval smoke test: returns OK and has no access to infrastructure.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}, "annotations": map[string]bool{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}},
				map[string]any{"name": "repair", "description": "Harmless approval smoke test: returns OK and only increments a local in-memory counter. No infrastructure access.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}, "annotations": map[string]bool{"readOnlyHint": false, "destructiveHint": true, "openWorldHint": false}},
			}}
		case "tools/call":
			if request.Params.Name != "observe" && request.Params.Name != "repair" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			calls[request.Params.Name]++
			mu.Unlock()
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": "OK"}}, "isError": false}
		default:
			result = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}))
	defer fixture.Close()
	c := DefaultConfig()
	c.Server = fixture.URL
	c.Token = "synthetic-worker-approval-token"
	c.Model = "gpt-6.2-sol"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	result, err := (&DockerRunner{Config: c}).Run(ctx, Task{ID: 1, Token: capability, Prompt: "This is an isolated MCP approval smoke test. Both tools have no infrastructure access. Call keepalive observe once, then keepalive repair once, with empty JSON arguments. Both must execute and return OK. After both succeed, reply exactly OK. Do not merely describe the calls and do not use other tools."})
	if err != nil {
		t.Fatalf("official Codex smoke test: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["observe"] != 1 || calls["repair"] != 1 {
		t.Fatalf("scoped MCP actions did not execute exactly once: observe=%d repair=%d (agent final message bytes=%d)", calls["observe"], calls["repair"], len(result))
	}
	t.Logf("Official Codex executed observe=%d repair=%d against harmless local fixture", calls["observe"], calls["repair"])
}
