package keepalive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentSelfReportCannotResolveIncident(t *testing.T) {
	e := testEngine(t)
	var recovered atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if recovered.Load() {
			fmt.Fprint(w, "correct data")
		} else {
			fmt.Fprint(w, "wrong data")
		}
	}))
	defer server.Close()
	if err := e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "cart", URL: server.URL, Namespace: "lab", ExpectBody: "correct data"}}, IntervalSeconds: 5, VerificationSuccesses: 3}); err != nil {
		t.Fatal(err)
	}
	e.Control("start")
	e.Sweep(context.Background())
	_, token, _ := e.CreateWorker("codex", "codex", "", "medium")
	lease, err := e.Claim(token, "", "medium")
	if err != nil || lease == nil {
		t.Fatalf("claim %v %#v", err, lease)
	}
	if err = e.Complete(token, lease.ID, lease.Token, "Fixed everything", ""); err != nil {
		t.Fatal(err)
	}
	e.Sweep(context.Background())
	var task Task
	e.db.First(&task, lease.ID)
	if task.Status == "resolved" {
		t.Fatal("trusted agent self-report while functional result was wrong")
	}
	recovered.Store(true)
	for i := 0; i < 2; i++ {
		e.Sweep(context.Background())
		e.db.First(&task, lease.ID)
		if task.Status == "resolved" {
			t.Fatal("resolved before consecutive independent checks")
		}
	}
	e.Sweep(context.Background())
	e.db.First(&task, lease.ID)
	if task.Status != "resolved" || task.VerifiedAt == nil {
		t.Fatalf("did not resolve after verified recovery: %#v", task)
	}
}

func TestExpiredWorkerLeaseRetainsEvidenceAndRevokesCapability(t *testing.T) {
	e := testEngine(t)
	e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "app", URL: "http://localhost:1234", Namespace: "lab"}}, IntervalSeconds: 5})
	e.Control("start")
	e.recordHealth("namespace:lab", false, "observed failure; rejected hypothesis retained")
	_, token, _ := e.CreateWorker("codex", "codex", "", "medium")
	lease, err := e.Claim(token, "", "medium")
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Second)
	e.db.Model(&Task{}).Where("id = ?", lease.ID).Update("lease_until", past)
	e.recoverExpired()
	if _, err = e.AuthorizeTask(lease.Token); err == nil {
		t.Fatal("expired capability accepted")
	}
	var task Task
	e.db.First(&task, lease.ID)
	if task.Status != "pending" || task.Evidence == "" || task.Attempts != 1 {
		t.Fatalf("lost investigation: %#v", task)
	}
	e.db.Model(&Task{}).Where("id = ?", lease.ID).Update("next_attempt_at", past)
	second, err := e.Claim(token, "", "medium")
	if err != nil || second == nil {
		t.Fatalf("reconnect did not resume: %v", err)
	}
	if second.Token == lease.Token {
		t.Fatal("reused old capability")
	}
}

func TestMCPRejectsWorkerCredentialAndUnscopedToolCalls(t *testing.T) {
	e := testEngine(t)
	_, workerToken, _ := e.CreateWorker("codex", "codex", "", "medium")
	req := httptest.NewRequest("POST", "/api/keepalive/worker/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+workerToken)
	response := httptest.NewRecorder()
	e.handleWorker(response, req)
	if response.Code != 401 {
		t.Fatalf("worker token authorized a task tool: %d", response.Code)
	}
}

func TestRedactionCoversNestedEnvironmentAndKnownTokens(t *testing.T) {
	e := testEngine(t)
	e.secretValues = []string{"only-test-secret-value"}
	if got := e.redact(`credential only-test-secret-value password=abc`); got == `credential only-test-secret-value password=abc` {
		t.Fatal("redaction did not run")
	}
	data := sanitize(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "DB_PASSWORD", "value": "sensitive"}}, "metadata": map[string]interface{}{"annotations": map[string]interface{}{"kubectl.kubernetes.io/last-applied-configuration": "old secret"}}})
	if containsText(jsonString(data), "sensitive") || containsText(jsonString(data), "old secret") {
		t.Fatal("nested credentials escaped redaction")
	}
}
func containsText(s, part string) bool {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return true
		}
	}
	return false
}

func TestLatencyExcludesOwnRateLimiter(t *testing.T) {
	e := testEngine(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer server.Close()
	for _, name := range []string{"first", "second"} {
		ok, evidence := e.checkHTTP(context.Background(), HTTPCheck{Name: name, URL: server.URL, Namespace: "lab", MaxLatencyMS: 100}, 0)
		if !ok {
			t.Fatal("instant upstream misclassified by own limiter: " + evidence)
		}
	}
}
func TestCancelledTaskCanRecoverAndResume(t *testing.T) {
	e := testEngine(t)
	e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "app", URL: "http://localhost:1234", Namespace: "lab"}}, IntervalSeconds: 5})
	e.Control("start")
	e.recordHealth("namespace:lab", false, "failure")
	_, token, _ := e.CreateWorker("one", "codex", "", "medium")
	lease, _ := e.Claim(token, "", "medium")
	if lease == nil {
		t.Fatal("missing lease")
	}
	e.CancelTask(lease.ID)
	e.Control("start")
	next, err := e.Claim(token, "", "medium")
	if err != nil || next == nil {
		t.Fatal("cancelled scope cannot be resumed", err)
	}
	e.CancelTask(next.ID)
	for i := 0; i < 3; i++ {
		if err = e.recordHealth("namespace:lab", true, "recovered independently"); err != nil {
			t.Fatal(err)
		}
	}
	var task Task
	e.db.First(&task, next.ID)
	if task.Status != "resolved" {
		t.Fatal("cancelled incident never resolves after actual recovery")
	}
}
