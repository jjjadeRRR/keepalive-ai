package keepalive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var readSSHCommand = regexp.MustCompile(`^(uname( -a)?|uptime|hostname|df -h|free -m|cat /etc/os-release|ps -eo [a-zA-Z,]+|systemctl --failed --no-pager|systemctl status [a-zA-Z0-9_.@-]+ --no-pager|journalctl -u [a-zA-Z0-9_.@-]+ --since=-5min --lines=100 --no-pager)$`)

func (e *Engine) Observe(ctx context.Context, capability string, req ObserveRequest) (output string, failure error) {
	task, err := e.AuthorizeTask(capability)
	if err != nil {
		return "", err
	}
	defer func() {
		detail := fmt.Sprintf("%s namespace=%s resource=%s name=%s host=%s", req.Kind, req.Namespace, req.Resource, req.Name, req.Host)
		if failure != nil {
			detail += " error=" + failure.Error()
		} else {
			detail += "\nOutput:\n" + limit(output, 4000)
		}
		e.note(task.ID, "observe", detail)
	}()
	switch req.Kind {
	case "inventory":
		var rows []Inventory
		e.db.Order("kind, namespace, name").Limit(300).Find(&rows)
		return e.redact(limit(jsonString(rows), 50000)), nil
	case "kubernetes":
		data, err := e.kubeRead(ctx, req.Namespace, req.Resource, req.Name, 10*time.Second)
		if err != nil {
			return "", err
		}
		if req.Resource == "configmaps" {
			strip := func(m map[string]interface{}) { delete(m, "data"); delete(m, "binaryData") }
			strip(data)
			for _, v := range items(data) {
				if m, ok := v.(map[string]interface{}); ok {
					strip(m)
				}
			}
		}
		return e.redact(limit(jsonString(sanitize(data)), 50000)), nil
	case "logs":
		return e.kubeLogs(ctx, req.Namespace, req.Name)
	case "events":
		data, err := e.kubeRead(ctx, req.Namespace, "events", "", 10*time.Second)
		if err != nil {
			return "", err
		}
		events := []interface{}{}
		for _, v := range items(data) {
			m, _ := v.(map[string]interface{})
			stamp := textValue(m["lastTimestamp"])
			if stamp == "" {
				stamp = textValue(m["eventTime"])
			}
			if stamp == "" {
				stamp = textValue(nested(m, "metadata", "creationTimestamp"))
			}
			if t, err := time.Parse(time.RFC3339, stamp); err == nil && time.Since(t) > 5*time.Minute {
				continue
			}
			events = append(events, m)
		}
		if len(events) > 100 {
			events = events[len(events)-100:]
		}
		return e.redact(limit(jsonString(sanitize(events)), 32000)), nil
	case "http":
		for _, check := range e.currentConfig().HTTPChecks {
			if check.Name == req.CheckName {
				ok, msg := e.checkHTTP(ctx, check, 5*time.Second)
				return jsonString(map[string]interface{}{"healthy": ok, "evidence": msg}), nil
			}
		}
		return "", errors.New("functional check not configured")
	case "ssh":
		if !readSSHCommand.MatchString(req.Command) {
			return "", errors.New("SSH observation command must be a permitted read-only command; mutations use repair")
		}
		result, err := e.sshCall(ctx, task, "ssh.execute_command", req.Host, req.Command)
		if err == nil {
			e.note(task.ID, "observe", "SSH "+req.Host+": "+req.Command)
		}
		return result, err
	default:
		return "", errors.New("unknown observation kind")
	}
}

// beginOperation registers cancellation under the same mutex used by Stop.
// A capability re-check occurs immediately before the transport is started.
func (e *Engine) beginOperation(parent context.Context, capability string) (*Task, context.Context, func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	task, err := e.authorizeLocked(capability)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, busy := e.active[task.ID]; busy {
		return nil, nil, nil, errors.New("a mutation for this task is already executing")
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	e.active[task.ID] = cancel
	end := func() { cancel(); e.mu.Lock(); delete(e.active, task.ID); e.mu.Unlock() }
	return task, ctx, end, nil
}
func (e *Engine) Repair(ctx context.Context, capability string, req RepairRequest) (string, error) {
	if strings.TrimSpace(req.Reason) == "" || len(req.Reason) > 2000 {
		return "", errors.New("a bounded evidence-based reason is required")
	}
	task, opCtx, end, err := e.beginOperation(ctx, capability)
	if err != nil {
		return "", err
	}
	defer end()
	e.note(task.ID, "repair_requested", req.Kind+": "+req.Reason)
	switch req.Kind {
	case "kubernetes_patch":
		return e.kubernetesPatch(opCtx, task, req)
	case "ssh":
		cfg := e.currentConfig()
		conn, err := e.connection(cfg.SSHInstanceID, "ssh")
		if err != nil {
			return "", err
		}
		commands := commandLines(conn.Settings["ssh_allowed_commands"])
		if !contains(commands, req.Command) || strings.ContainsAny(req.Command, "\r\n") || req.Host == "" {
			return "", errors.New("SSH repair must exactly match an operator-configured allowed command and host")
		}
		// When Kubernetes credentials coexist, never let an SSH command mutate
		// the same cluster through kubectl outside the namespaced API policy.
		for _, forbidden := range []string{"kubectl", "kubeconfig", "k3s", "docker ", "sudo ", "ssh ", "sh -c", "bash ", ";", "&&", "||", "`", "$(", ">", "|"} {
			if strings.Contains(req.Command, forbidden) {
				return "", errors.New("SSH repair is outside the P0 exact-command policy")
			}
		}
		// A connector can address the same host by hostname, IP or several
		// configured aliases. Serialize P0 writes across that connector so an
		// alias cannot bypass the lock held until independent verification.
		resource := fmt.Sprintf("ssh:%d", cfg.SSHInstanceID)
		// Respect unexpired per-host locks written by earlier P0 versions,
		// including a previous lease of the same task after a restart.
		var legacyLocks int64
		if err := e.db.Model(&ResourceLock{}).Where("resource LIKE ? AND expires_at > ? AND (task_id <> ? OR lease_hash <> ?)", resource+"/%", time.Now(), task.ID, task.TokenHash).Count(&legacyLocks).Error; err != nil {
			return "", err
		}
		if legacyLocks > 0 {
			return "", errors.New("SSH connector is locked by an earlier recovery operation")
		}
		if err = e.TryLock(task.ID, resource); err != nil {
			return "", err
		}
		op := Operation{TaskID: task.ID, Kind: "ssh", Resource: resource, Name: req.Host, Status: "running", Message: e.redact(req.Command + " — " + req.Reason)}
		if err = e.db.Create(&op).Error; err != nil {
			return "", err
		}
		result, err := e.sshCall(opCtx, task, "ssh.execute_command", req.Host, req.Command)
		status := "completed"
		message := "Remote command returned; independent verification is still required"
		if err != nil {
			status = "unknown"
			message = "Remote operation may outlive this request: " + err.Error()
		}
		e.db.Model(&op).Updates(map[string]interface{}{"status": status, "message": message})
		e.guard.Clear()
		if err == nil {
			e.note(task.ID, "repair", op.Message)
		}
		return result, err
	default:
		return "", errors.New("unknown repair kind")
	}
}
func commandLines(v interface{}) []string {
	switch x := v.(type) {
	case string:
		out := []string{}
		for _, s := range strings.Split(x, "\n") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []interface{}:
		out := []string{}
		for _, v := range x {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func (e *Engine) sshCall(ctx context.Context, task *Task, method, host, command string) (string, error) {
	cfg := e.currentConfig()
	if cfg.SSHInstanceID == 0 {
		return "", errors.New("SSH connector is not configured")
	}
	conn, err := e.connection(cfg.SSHInstanceID, "ssh")
	if err != nil {
		return "", err
	}
	if host != "" {
		found := false
		hosts, _ := conn.Settings["ssh_hosts"].([]interface{})
		for _, v := range hosts {
			h, _ := v.(map[string]interface{})
			if h["hostname"] == host || h["address"] == host {
				found = true
			}
		}
		if !found {
			return "", errors.New("SSH host outside configured connector")
		}
	}
	if e.gatewayURL == "" {
		return "", errors.New("Akmatori MCP Gateway is unavailable")
	}
	args := map[string]interface{}{"logical_name": conn.LogicalName}
	if command != "" {
		args["command"] = command
	}
	if host != "" {
		args["servers"] = []string{host}
	}
	body := []byte(jsonString(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]interface{}{"name": method, "arguments": args, "instance": conn.LogicalName}}))
	req, err := http.NewRequestWithContext(ctx, "POST", e.gatewayURL+"/mcp", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Incident-ID", fmt.Sprintf("keepalive-%d", func() uint {
		if task != nil {
			return task.ID
		}
		return 0
	}()))
	req.Header.Set("X-Tool-Allowlist", jsonString([]map[string]interface{}{{"instance_id": conn.ID, "logical_name": conn.LogicalName, "tool_type": "ssh"}}))
	resp, err := e.http.Do(req)
	if err != nil {
		return "", errors.New("MCP Gateway SSH request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("MCP Gateway HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(raw) > 65536 {
		return "", errors.New("MCP Gateway response exceeds 64 KiB budget")
	}
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error interface{} `json:"error"`
	}
	if json.Unmarshal(raw, &rpc) != nil || rpc.Error != nil || rpc.Result.IsError {
		return "", errors.New("MCP Gateway rejected SSH action")
	}
	texts := []string{}
	for _, c := range rpc.Result.Content {
		texts = append(texts, c.Text)
	}
	result := e.redact(strings.Join(texts, "\n"))
	// The existing SSH gateway reports per-host errors inside tool results.
	var data map[string]interface{}
	if json.Unmarshal([]byte(result), &data) == nil {
		if number(nested(data, "summary", "failed")) > 0 || (nested(data, "summary", "reachable") != nil && number(nested(data, "summary", "reachable")) < number(nested(data, "summary", "total"))) {
			return result, errors.New("SSH command/connectivity failed on a configured host")
		}
	}
	return limit(result, 32000), nil
}
