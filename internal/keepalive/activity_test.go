package keepalive

import (
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

func TestActivityIsVisibleInExistingIncidentTimeline(t *testing.T) {
	e := testEngine(t)
	e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "app", URL: "http://localhost:1234", Namespace: "lab"}}, IntervalSeconds: 5})
	e.Control("start")
	e.recordHealth("namespace:lab", false, "failed check")
	_, token, _ := e.CreateWorker("codex", "codex", "", "medium")
	lease, _ := e.Claim(token, "", "medium")
	if lease == nil {
		t.Fatal("missing task")
	}
	e.note(lease.ID, "observe", "Observed pods and rollout; credentials=hidden")
	var run database.AgentRun
	e.db.Where("scope_uuid = ?", lease.IncidentUUID).First(&run)
	if !strings.Contains(run.FullLog, "Observed pods and rollout") {
		t.Fatal("existing incident timeline lost the investigation history")
	}
	if err := e.CancelTask(lease.ID); err != nil {
		t.Fatal(err)
	}
	e.db.First(&run, run.ID)
	if run.Status == database.AgentRunStatusRunning {
		t.Fatal("cancelled session is still marked running")
	}
}

func TestProtectedCheckerAndTrafficResourcesAreRecognized(t *testing.T) {
	for _, name := range []string{"loadgen", "production-checker", "scoreboard", "traffic-generator", "k6"} {
		object := map[string]interface{}{"metadata": map[string]interface{}{"name": name}}
		if !protectedObject(object) {
			t.Fatalf("protected resource %s was allowed", name)
		}
	}
	object := map[string]interface{}{"metadata": map[string]interface{}{"name": "normal-service", "labels": map[string]interface{}{"keepalive.ai/protected": "true"}}}
	if !protectedObject(object) {
		t.Fatal("explicit protection label was ignored")
	}
	if protectedObject(map[string]interface{}{"metadata": map[string]interface{}{"name": "orders"}}) {
		t.Fatal("ordinary service incorrectly protected")
	}
}
