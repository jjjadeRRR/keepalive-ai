package keepaliveworker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeDocker(t *testing.T, runBody string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "docker")
	// Inputs are fixed test code, never real prompts or credentials.
	script := "#!/bin/sh\nset -eu\ncd '" + dir + "'\ncase \"$1\" in\nrun)\n" + runBody + "\n;;\nrm)\nif [ -f pid ]; then kill \"$(cat pid)\" 2>/dev/null || true; fi\ntouch removed\n;;\nesac\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func TestDockerRunnerReportsFinalMessageWithoutForwardingRawOutput(t *testing.T) {
	path, dir := fakeDocker(t, "cat >/dev/null\nprintf '%s\\n' 'untrusted diagnostic' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"repaired task-secret\"}}' '{\"type\":\"turn.completed\",\"usage\":{}}'")
	c := testConfig(t, "https://server.example")
	c.DockerBinary = path
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	result, err := (&DockerRunner{Config: c}).Run(context.Background(), Task{ID: 1, Prompt: "inspect", Token: "task-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if result != "repaired [redacted]" {
		t.Fatalf("unexpected result %q", result)
	}
	if _, err := os.Stat(filepath.Join(dir, "removed")); err != nil {
		t.Fatal("container cleanup was not attempted")
	}
}

func TestDockerRunnerRemovesContainerOnCancellation(t *testing.T) {
	path, dir := fakeDocker(t, "echo $$ >pid\ncat >/dev/null\nwhile :; do sleep 0.02; done")
	c := testConfig(t, "https://server.example")
	c.DockerBinary = path
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := (&DockerRunner{Config: c}).Run(ctx, Task{ID: 1, Prompt: "inspect", Token: "lease"})
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("cancellation error=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "removed")); err != nil {
		t.Fatal("cancellation did not remove container")
	}
}

func TestDockerRunnerReportsSafeActionableClientErrors(t *testing.T) {
	for _, test := range []struct {
		name, stdout, stderr, want string
		exit                       int
	}{
		{"model access", `{"type":"turn.failed","error":{"message":"The model is not supported with a ChatGPT account. worker-secret task-secret local-auth-secret","code":"model_not_found"}}`, "", "model is unavailable", 1},
		{"actual workspace routing failure", `{"type":"error","message":"Reconnecting... 5/5 (workspace routing discovery failed)"}` + "\n" + `{"type":"turn.failed","error":{"message":"workspace routing discovery failed"}}`, "failed to refresh available models: request timed out", "workspace routing discovery failed", 1},
		{"error item", `{"type":"item.completed","item":{"id":"item_0","type":"error","message":"workspace routing discovery failed"}}`, "", "workspace routing discovery failed", 1},
		{"quota with zero exit", `{"type":"turn.failed","error":{"message":"Your usage limit has been reached. arbitrary-private-material","code":"usage_limit_reached"}}`, "", "usage limit", 0},
		{"JSON transport error", `{"type":"error","message":"stream disconnected before completion: error sending request for url (https://chatgpt.com/backend-api/codex/responses?secret=arbitrary-private-material)"}`, "", "official Codex service", 1},
		{"MCP auth", "", "Error: required MCP servers failed to initialize: keepalive; HTTP 403. Authorization: Bearer arbitrary-private-material", "MCP initialization failed (HTTP 403)", 1},
		{"empty stdin", "", "No prompt provided via stdin. arbitrary-private-material", "received no stdin prompt", 1},
		{"unsupported option", "", "error: unexpected argument '--ignore-user-config' found arbitrary-private-material", "CLI rejected an option", 2},
		{"unreadable auth mount", "", "cp: cannot open '/run/keepalive/auth.json' for reading: Permission denied arbitrary-private-material", "cannot read the local authentication file", 1},
		{"expired auth", `{"type":"error","message":"Your access token could not be refreshed because your refresh token was already used. arbitrary-private-material"}`, "", "authentication must be renewed", 1},
		{"unknown stderr", "", "arbitrary-private-material worker-secret task-secret local-auth-secret", "unclassified client error", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
			body := "cat >/dev/null\nprintf '%s\\n' " + quote(test.stdout) + "\nprintf '%s\\n' " + quote(test.stderr) + " >&2\nexit " + fmt.Sprint(test.exit)
			path, _ := fakeDocker(t, body)
			c := testConfig(t, "https://server.example")
			c.DockerBinary = path
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
			result, err := (&DockerRunner{Config: c}).Run(context.Background(), Task{ID: 1, Prompt: "inspect", Token: "task-secret"})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("missing actionable diagnosis %q: %v", test.want, err)
			}
			for _, secret := range []string{"arbitrary-private-material", "worker-secret", "task-secret", "local-auth-secret"} {
				if strings.Contains(result+err.Error(), secret) {
					t.Fatalf("client diagnostics exposed %q", secret)
				}
			}
			if len(err.Error()) > 1024 {
				t.Fatal("unbounded diagnostic")
			}
		})
	}
}

func TestDockerInvocationDisablesBuiltInAppMCP(t *testing.T) {
	c := testConfig(t, "https://server.example")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	args, _, err := (&DockerRunner{Config: c}).Invocation(Task{ID: 1, Token: "lease"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "features.apps=false") {
		t.Fatal("built-in codex_apps MCP must be disabled; only KEEPALIVE tools are authorized")
	}
}

func TestDockerInvocationPreapprovesOnlyKeepaliveObserveAndRepair(t *testing.T) {
	c := testConfig(t, "https://server.example")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	args, _, err := (&DockerRunner{Config: c}).Invocation(Task{ID: 1, Token: "lease"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, tool := range []string{"observe", "repair"} {
		if !strings.Contains(joined, `mcp_servers.keepalive.tools.`+tool+`.approval_mode="approve"`) {
			t.Errorf("%s MCP action lacks explicit scoped preapproval", tool)
		}
	}
	for _, forbidden := range []string{"--trust", "--yolo", "dangerously-bypass", "default_tools_approval_mode"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("unnecessary broader authority: %s", forbidden)
		}
	}
}

// This opt-in test uses the real pinned official CLI without making an AI call.
// Synthetic auth is sufficient to check native filesystem policy and MCP config.
func TestOfficialImagePolicy(t *testing.T) {
	image := os.Getenv("KEEPALIVE_TEST_WORKER_IMAGE")
	if image == "" {
		t.Skip("set KEEPALIVE_TEST_WORKER_IMAGE to test the built Docker image")
	}
	c := testConfig(t, "http://localhost:8080")
	c.Image = image
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	runner := &DockerRunner{Config: c}
	args, env, err := runner.Invocation(Task{ID: 1, Token: "synthetic-task-capability"}, "keepalive-policy-test")
	if err != nil {
		t.Fatal(err)
	}
	imageIndex := -1
	for i, arg := range args {
		if arg == image {
			imageIndex = i
			break
		}
	}
	if imageIndex < 0 {
		t.Fatal("missing image in invocation")
	}
	base := append([]string{}, args[:imageIndex+1]...)
	invoke := func(command []string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, c.DockerBinary, append(append([]string{}, base...), command...)...)
		cmd.Env = append(os.Environ(), env...)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	// Node's bundled roots can hide a missing OS trust store. The official
	// Rust Codex client uses system CA roots for provider/account HTTP calls.
	caArgs := append([]string{}, base[:len(base)-1]...)
	caArgs = append(caArgs, "--entrypoint", "node", image, "-e", `const fs=require("fs");if(fs.statSync("/etc/ssl/certs/ca-certificates.crt").size<1000)process.exit(1)`)
	caCtx, caCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer caCancel()
	if output, err := exec.CommandContext(caCtx, c.DockerBinary, caArgs...).CombinedOutput(); err != nil {
		t.Fatalf("official Codex system CA trust store missing: %v: %s", err, output)
	}
	if output, err := invoke([]string{"sandbox", "--", "/bin/sh", "-c", "cat /etc/os-release >/dev/null"}); err != nil {
		t.Fatalf("ordinary native read failed: %v: %s", err, output)
	}
	for _, path := range []string{"/run/keepalive/auth.json", "/home/node/.codex/auth.json", "/proc/self/environ"} {
		output, err := invoke([]string{"sandbox", "--", "/bin/sh", "-c", "cat " + path + " >/dev/null"})
		if err == nil || !strings.Contains(output, "Permission denied") {
			t.Fatalf("native read of protected path %s not denied: %v: %s", path, err, output)
		}
	}
	var configArgs []string
	for i := imageIndex + 1; i < len(args); i++ {
		if args[i] == "-c" && i+1 < len(args) {
			configArgs = append(configArgs, args[i], args[i+1])
			i++
		}
	}
	if output, err := invoke(append(configArgs, "mcp", "list", "--json")); err != nil {
		t.Fatalf("official CLI rejected worker MCP config: %v: %s", err, output)
	} else if !strings.Contains(output, "keepalive") || strings.Contains(output, "synthetic-task-capability") {
		t.Fatal("MCP missing or capability value exposed")
	}
}
