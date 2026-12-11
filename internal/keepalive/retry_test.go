package keepalive

import (
	"testing"
)

func TestManualRetryRetainsAttemptHistoryAndGrantsBoundedBudget(t *testing.T) {
	e := testEngine(t)
	e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "app", URL: "http://localhost:1234", Namespace: "lab"}}, IntervalSeconds: 5, MaxAttempts: 1})
	e.Control("start")
	e.recordHealth("namespace:lab", false, "functional failure")
	_, token, _ := e.CreateWorker("codex", "codex", "", "medium")
	lease, _ := e.Claim(token, "", "medium")
	if lease == nil {
		t.Fatal("missing task")
	}
	if err := e.Complete(token, lease.ID, lease.Token, "", "provider unavailable"); err != nil {
		t.Fatal(err)
	}
	if next, _ := e.Claim(token, "", "medium"); next != nil {
		t.Fatal("exhausted task retried automatically")
	}
	if err := e.RetryTask(lease.ID); err != nil {
		t.Fatal(err)
	}
	next, err := e.Claim(token, "", "medium")
	if err != nil || next == nil {
		t.Fatal("explicit retry did not issue a fresh lease", err)
	}
	var task Task
	e.db.First(&task, lease.ID)
	if task.Attempts != 2 {
		t.Fatal("manual retry erased attempt history")
	}
	if next.Token == lease.Token {
		t.Fatal("manual retry reused a capability")
	}
	e.Complete(token, next.ID, next.Token, "", "still unavailable")
	if again, _ := e.Claim(token, "", "medium"); again != nil {
		t.Fatal("manual retry bypassed bounded retry policy")
	}
}

func TestManualRetryRefusesUnknownRemoteOperation(t *testing.T) {
	e := testEngine(t)
	task := Task{Scope: "namespace:lab", Status: "blocked", Attempts: 3}
	e.db.Create(&task)
	e.db.Create(&Operation{TaskID: task.ID, Kind: "ssh", Status: "unknown"})
	if err := e.RetryTask(task.ID); err == nil {
		t.Fatal("retry allowed while remote execution outcome is unknown")
	}
}
