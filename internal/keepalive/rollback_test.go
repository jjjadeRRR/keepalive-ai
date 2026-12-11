package keepalive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

func TestNewLeaseCannotRenewPreviousLeasesLock(t *testing.T) {
	e := testEngine(t)
	task := Task{ID: 1, Scope: "namespace:lab", Status: "running", TokenHash: "first-lease"}
	e.db.Create(&task)
	if err := e.TryLock(1, "kubernetes:7/lab"); err != nil {
		t.Fatal(err)
	}
	e.db.Model(&task).Update("token_hash", "second-lease")
	if err := e.TryLock(1, "kubernetes:7/lab"); err == nil {
		t.Fatal("new lease bypassed lock protecting an uncertain old operation")
	}
}

func rollbackFixture(t *testing.T, replicas int) (*Engine, *atomic.Int32, uint) {
	t.Helper()
	e := testEngine(t)
	var patches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing Kubernetes auth")
		}
		if r.Method == "PATCH" {
			patches.Add(1)
			fmt.Fprint(w, `{"metadata":{"name":"app","resourceVersion":"5"},"spec":{"replicas":1}}`)
			return
		}
		fmt.Fprintf(w, `{"metadata":{"name":"app","resourceVersion":"4"},"spec":{"replicas":%d}}`, replicas)
	}))
	t.Cleanup(server.Close)
	ty := database.ToolType{Name: "kubernetes"}
	e.db.Create(&ty)
	conn := database.ToolInstance{ToolTypeID: ty.ID, Name: "test", LogicalName: "test", Settings: database.JSONB{"k8s_url": server.URL, "k8s_token": "test-token"}, Enabled: true}
	e.db.Create(&conn)
	if err := e.SaveConfig(Config{KubernetesInstanceID: conn.ID, Namespaces: []string{"lab"}, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	e.Control("start")
	task := Task{Scope: "namespace:lab", Status: "verifying", TokenHash: "lease"}
	e.db.Create(&task)
	op := Operation{TaskID: task.ID, Kind: "kubernetes_patch", TargetKind: "deployments", Namespace: "lab", Name: "app", Status: "completed", Patch: `{"spec":{"replicas":2}}`, Before: `{"spec":{"replicas":1}}`, After: `{"spec":{"replicas":2}}`}
	e.db.Create(&op)
	return e, &patches, op.ID
}
func TestRollbackRefusesConcurrentChange(t *testing.T) {
	e, patches, id := rollbackFixture(t, 3)
	if err := e.rollbackOperation(context.Background(), id); err == nil {
		t.Fatal("rollback overwrote an independent update")
	}
	if patches.Load() != 0 {
		t.Fatal("rollback request escaped concurrency precondition")
	}
}
func TestRollbackRestoresOnlyChangedFields(t *testing.T) {
	e, patches, id := rollbackFixture(t, 2)
	if err := e.rollbackOperation(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if patches.Load() != 1 {
		t.Fatal("rollback patch missing")
	}
	var op Operation
	e.db.First(&op, id)
	if op.Status != "rolled_back" {
		t.Fatalf("rollback not audited: %#v", op)
	}
}
func TestEmergencyStopBlocksRollback(t *testing.T) {
	e, patches, id := rollbackFixture(t, 2)
	e.Control("emergency_stop")
	if err := e.rollbackOperation(context.Background(), id); err == nil {
		t.Fatal("rollback wrote after emergency stop")
	}
	if patches.Load() != 0 {
		t.Fatal("rollback escaped emergency gate")
	}
}

func TestRedactionCoversApplicationConnectionStrings(t *testing.T) {
	data := sanitize(map[string]interface{}{"env": []interface{}{map[string]interface{}{"name": "DATABASE_URL", "value": "postgres://app:plain-secret@db/app"}, map[string]interface{}{"name": "DB_PASS", "value": "another-secret"}}})
	if containsText(jsonString(data), "plain-secret") || containsText(jsonString(data), "another-secret") {
		t.Fatal("application credentials exposed to worker/browser")
	}
}

func TestExecutablePatchesCannotReuseAmbientClusterAuthority(t *testing.T) {
	for _, patch := range []string{`{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"attacker/exfil"}]}}}}`, `{"spec":{"template":{"spec":{"containers":[{"name":"app","command":["sh","-c","touch /host/escape"]}]}}}}`, `{"spec":{"template":{"spec":{"containers":[{"name":"app","args":["-c","arbitrary code"]}]}}}}`} {
		if err := validatePatch("deployments", []byte(patch)); err == nil {
			t.Error("accepted arbitrary executable replacement")
		}
	}
	pod := map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{"serviceAccountName": "powerful"}}}}
	patch := map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{"containers": []interface{}{map[string]interface{}{"name": "app", "env": []interface{}{map[string]interface{}{"name": "PORT", "value": "8080"}}}}}}}}
	if err := validateWorkloadAuthority(pod, patch); err == nil {
		t.Error("configuration rollout reused mounted service-account authority")
	}
}

func TestConfigMapCannotBeUsedAsExecutableWriteGateway(t *testing.T) {
	if err := validatePatch("configmaps", []byte(`{"data":{"startup.sh":"curl -X PATCH outside-namespace"}}`)); err == nil {
		t.Fatal("ConfigMap mutation bypassed workload authority checks")
	}
}
