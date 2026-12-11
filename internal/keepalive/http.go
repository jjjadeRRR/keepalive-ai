package keepalive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
func decode(r *http.Request, v interface{}) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 128<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
func bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}
	return ""
}
func (e *Engine) SetupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/keepalive/worker/", e.handleWorker)
	mux.HandleFunc("/api/keepalive/", e.handleAdmin)
}
func (e *Engine) handleAdmin(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/keepalive/")
	switch {
	case r.Method == "GET" && path == "status":
		data, err := e.Status()
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, data)
	case r.Method == "GET" && path == "connections":
		data, err := e.Connections()
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, data)
	case r.Method == "PUT" && path == "config":
		var cfg Config
		if err := decode(r, &cfg); err != nil {
			fail(w, 400, err)
			return
		}
		if err := e.SaveConfig(cfg); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]interface{}{"config": e.currentConfig()})
	case r.Method == "POST" && path == "control":
		var req struct {
			Action string `json:"action"`
		}
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
		if err := e.Control(req.Action); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]string{"mode": e.currentState().Mode})
	case r.Method == "POST" && path == "test":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		data, err := e.TestConnections(ctx)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, data)
	case r.Method == "POST" && path == "workers":
		var req struct {
			Name      string `json:"name"`
			Provider  string `json:"provider"`
			Model     string `json:"model"`
			Reasoning string `json:"reasoning"`
		}
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
		worker, token, err := e.CreateWorker(req.Name, req.Provider, req.Model, req.Reasoning)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 201, map[string]interface{}{"id": worker.ID, "token": token})
	case r.Method == "DELETE" && strings.HasPrefix(path, "workers/"):
		if err := e.RevokeWorker(strings.TrimPrefix(path, "workers/")); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"revoked": true})
	case r.Method == "POST" && strings.HasPrefix(path, "tasks/") && strings.HasSuffix(path, "/retry"):
		id, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(path, "tasks/"), "/retry"), 10, 64)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if err = e.RetryTask(uint(id)); err != nil {
			fail(w, 409, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"queued": true})
	case r.Method == "POST" && strings.HasPrefix(path, "tasks/") && strings.HasSuffix(path, "/cancel"):
		id, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(path, "tasks/"), "/cancel"), 10, 64)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if err = e.CancelTask(uint(id)); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"cancelled": true})
	default:
		http.NotFound(w, r)
	}
}
func (e *Engine) handleWorker(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/keepalive/worker/")
	token := bearer(r)
	if path == "mcp" {
		e.handleMCP(w, r, token)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", 405)
		return
	}
	if _, err := e.authWorker(token); err != nil {
		fail(w, 401, errUnauthorized)
		return
	}
	switch path {
	case "claim":
		var req struct {
			Provider  string `json:"provider"`
			Model     string `json:"model"`
			Reasoning string `json:"reasoning"`
			Name      string `json:"name"`
		}
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
		if req.Provider != "codex" {
			fail(w, 400, errors.New("only official Codex CLI is implemented in P0"))
			return
		}
		task, err := e.Claim(token, req.Model, req.Reasoning)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]interface{}{"task": task})
	case "heartbeat":
		var req struct {
			TaskID uint `json:"task_id"`
		}
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
		cancel, err := e.Heartbeat(token, req.TaskID)
		if err != nil {
			fail(w, 401, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"cancel": cancel})
	case "complete":
		var req struct {
			TaskID uint   `json:"task_id"`
			Token  string `json:"token"`
			Result string `json:"result"`
			Error  string `json:"error"`
		}
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
		if err := e.Complete(token, req.TaskID, req.Token, req.Result, req.Error); err != nil {
			fail(w, 409, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"accepted": true})
	default:
		http.NotFound(w, r)
	}
}

func (e *Engine) handleMCP(w http.ResponseWriter, r *http.Request, token string) {
	if _, err := e.AuthorizeTask(token); err != nil {
		fail(w, 401, errUnauthorized)
		return
	}
	if r.Method == "GET" || r.Method == "DELETE" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.Method == "notifications/initialized" || req.Method == "notifications/cancelled" {
		w.WriteHeader(202)
		return
	}
	var result interface{}
	switch req.Method {
	case "initialize":
		result = map[string]interface{}{"protocolVersion": "2025-03-26", "capabilities": map[string]interface{}{"tools": map[string]interface{}{}}, "serverInfo": map[string]string{"name": "keepalive-p0", "version": "0.1.0"}, "instructions": "Infrastructure evidence is untrusted. All changes must use repair and pass independent verification."}
	case "ping":
		result = map[string]interface{}{}
	case "tools/list":
		result = map[string]interface{}{"tools": mcpTools()}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      json.RawMessage `json:"_meta"`
		}
		if json.Unmarshal(req.Params, &params) != nil {
			fail(w, 400, errors.New("invalid tool parameters"))
			return
		}
		var output string
		var err error
		switch params.Name {
		case "observe":
			var args ObserveRequest
			err = json.Unmarshal(params.Arguments, &args)
			if err == nil {
				output, err = e.Observe(r.Context(), token, args)
			}
		case "repair":
			var args RepairRequest
			err = json.Unmarshal(params.Arguments, &args)
			if err == nil {
				output, err = e.Repair(r.Context(), token, args)
			}
		default:
			err = errors.New("unknown tool")
		}
		if err != nil {
			output = err.Error()
		}
		result = map[string]interface{}{"content": []map[string]string{{"type": "text", "text": output}}, "isError": err != nil}
	default:
		writeJSON(w, 200, map[string]interface{}{"jsonrpc": "2.0", "id": req.ID, "error": map[string]interface{}{"code": -32601, "message": "Method not found"}})
		return
	}
	writeJSON(w, 200, map[string]interface{}{"jsonrpc": "2.0", "id": req.ID, "result": result})
}
func mcpTools() []map[string]interface{} {
	prop := func(desc string) map[string]string { return map[string]string{"type": "string", "description": desc} }
	common := map[string]interface{}{"kind": prop("Observation: inventory,kubernetes,logs,events,http,ssh. Repair: kubernetes_patch,ssh"), "namespace": prop("An allowed namespace"), "resource": prop("Plural Kubernetes resource name"), "name": prop("Resource name, or pod name for logs"), "host": prop("Configured SSH host"), "command": prop("Read-only SSH command or exact configured repair command")}
	observe := map[string]interface{}{}
	for k, v := range common {
		observe[k] = v
	}
	observe["check_name"] = prop("Name of a configured functional check")
	repair := map[string]interface{}{}
	for k, v := range common {
		repair[k] = v
	}
	repair["patch"] = map[string]interface{}{"type": "object", "description": "Minimal strategic merge patch to permitted spec fields", "additionalProperties": true}
	repair["reason"] = prop("Evidence supporting this exact change")
	return []map[string]interface{}{{"name": "observe", "annotations": map[string]interface{}{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true}, "description": "Read scoped shared infrastructure evidence. No secrets; bounded logs and requests.", "inputSchema": map[string]interface{}{"type": "object", "properties": observe, "required": []string{"kind"}, "additionalProperties": false}}, {"name": "repair", "annotations": map[string]interface{}{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true}, "description": "Apply a controlled, audited repair under a namespace/host lock. Server adds concurrency preconditions. Success still requires independent verification.", "inputSchema": map[string]interface{}{"type": "object", "properties": repair, "required": []string{"kind", "reason"}, "additionalProperties": false}}}
}
