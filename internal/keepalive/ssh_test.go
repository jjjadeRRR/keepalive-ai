package keepalive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
)

func TestSSHHostAliasesCannotBypassWriterLock(t *testing.T) {
	e := testEngine(t)
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"result":{"content":[{"text":"command completed"}]}}`)
	}))
	defer gateway.Close()
	e.gatewayURL = gateway.URL
	ty := database.ToolType{Name: "ssh"}
	if err := e.db.Create(&ty).Error; err != nil {
		t.Fatal(err)
	}
	conn := database.ToolInstance{ToolTypeID: ty.ID, Name: "SSH", LogicalName: "ssh", Enabled: true,
		Settings: database.JSONB{"ssh_known_hosts_policy": "strict", "ssh_allowed_commands": "/opt/service restart",
			"ssh_hosts": []interface{}{map[string]interface{}{"hostname": "primary", "address": "127.0.0.1"}}}}
	if err := e.db.Create(&conn).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.SaveConfig(Config{SSHInstanceID: conn.ID, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	if err := e.Control("start"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"ssh", "namespace:lab"} {
		if err := e.recordHealth(scope, false, "service unavailable"); err != nil {
			t.Fatal(err)
		}
	}
	_, firstToken, _ := e.CreateWorker("first", "codex", "", "medium")
	_, secondToken, _ := e.CreateWorker("second", "codex", "", "medium")
	first, err := e.Claim(firstToken, "", "medium")
	if err != nil || first == nil {
		t.Fatalf("first claim: %v", err)
	}
	second, err := e.Claim(secondToken, "", "medium")
	if err != nil || second == nil {
		t.Fatalf("second claim: %v", err)
	}
	repair := RepairRequest{Kind: "ssh", Host: "primary", Command: "/opt/service restart", Reason: "observed service failure"}
	legacy := ResourceLock{Resource: fmt.Sprintf("ssh:%d/127.0.0.1", conn.ID), TaskID: second.ID,
		LeaseHash: "previous-lease", ExpiresAt: time.Now().Add(time.Minute)}
	if err := e.db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.Repair(context.Background(), first.Token, repair); err == nil {
		t.Fatal("ignored an unexpired per-host lock from an earlier P0 version")
	}
	if err := e.db.Model(&legacy).Update("task_id", first.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.Repair(context.Background(), first.Token, repair); err == nil {
		t.Fatal("ignored a previous lease's per-host lock for the same task")
	}
	if calls.Load() != 0 {
		t.Fatal("action reached gateway despite an earlier operation's lock")
	}
	if err := e.db.Model(&legacy).Update("expires_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.Repair(context.Background(), first.Token, repair); err != nil {
		t.Fatal(err)
	}
	repair.Host = "127.0.0.1"
	if _, err := e.Repair(context.Background(), second.Token, repair); err == nil {
		t.Fatal("second writer bypassed lock using the same host's address")
	}
	if calls.Load() != 1 {
		t.Fatalf("conflicting action reached gateway: %d calls", calls.Load())
	}
	// The lease owner can still inspect/retry the command via either alias.
	if _, err := e.Repair(context.Background(), first.Token, repair); err != nil {
		t.Fatal(err)
	}
	if err := e.Complete(firstToken, first.ID, first.Token, "command returned", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Repair(context.Background(), second.Token, repair); err == nil {
		t.Fatal("second writer bypassed lock during independent verification")
	}
	var owner Task
	if err := e.db.First(&owner, first.ID).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := e.recordHealth(owner.Scope, true, "independent check passed"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Repair(context.Background(), second.Token, repair); err != nil {
		t.Fatal("verified recovery did not release connector lock:", err)
	}
}
