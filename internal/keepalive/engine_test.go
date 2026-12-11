package keepalive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func testEngine(t *testing.T) *Engine {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared&_busy_timeout=5000", strings.ReplaceAll(t.Name(), "/", "_"))), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	if err = db.AutoMigrate(&database.ToolType{}, &database.ToolInstance{}, &database.Incident{}, &database.Alert{}, &database.AgentRun{}); err != nil {
		t.Fatal(err)
	}
	e, err := New(db, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestConfigRejectsUnscopedCluster(t *testing.T) {
	e := testEngine(t)
	for _, ns := range [][]string{nil, {"*"}, {"default/../kube-system"}, {"kube-system"}} {
		err := e.SaveConfig(Config{KubernetesInstanceID: 1, Namespaces: ns, IntervalSeconds: 30})
		if err == nil {
			t.Fatalf("accepted unsafe scope %#v", ns)
		}
	}
}

func TestEmergencyStopRevokesLeasesAndMonitoringContinues(t *testing.T) {
	e := testEngine(t)
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); fmt.Fprint(w, "broken") }))
	defer target.Close()
	if err := e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "cart", URL: target.URL, Namespace: "lab", ExpectBody: "correct"}}, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	if err := e.Control("start"); err != nil {
		t.Fatal(err)
	}
	e.Sweep(context.Background())
	worker, workerToken, err := e.CreateWorker("alice", "codex", "", "medium")
	if err != nil {
		t.Fatal(err)
	}
	task, err := e.Claim(workerToken, "", "medium")
	if err != nil || task == nil {
		t.Fatalf("claim: %v %#v", err, task)
	}
	if worker.ID == "" {
		t.Fatal("missing worker id")
	}
	if _, err = e.AuthorizeTask(task.Token); err != nil {
		t.Fatal(err)
	}
	if err = e.Control("emergency_stop"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.AuthorizeTask(task.Token); err == nil {
		t.Fatal("stale task capability survived emergency stop")
	}
	before := requests.Load()
	e.guard.Clear()
	e.Sweep(context.Background())
	if requests.Load() <= before {
		t.Fatal("monitoring stopped with mutations")
	}
	if next, err := e.Claim(workerToken, "", "medium"); err != nil || next != nil {
		t.Fatalf("claimed while stopped: %v %#v", err, next)
	}
}

func TestConcurrentClaimsHaveOneOwner(t *testing.T) {
	e := testEngine(t)
	if err := e.SaveConfig(Config{HTTPChecks: []HTTPCheck{{Name: "x", URL: "http://localhost:1234", Namespace: "lab"}}, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	if err := e.Control("start"); err != nil {
		t.Fatal(err)
	}
	e.recordHealth("http:lab", false, "functional failure")
	_, token, err := e.CreateWorker("one", "codex", "", "medium")
	if err != nil {
		t.Fatal(err)
	}
	var claims atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, err := e.Claim(token, "", "medium")
			if err != nil {
				t.Error(err)
			}
			if task != nil {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("got %d leases for one task", claims.Load())
	}
}

func TestResourceLocksSerializeDifferentTasks(t *testing.T) {
	e := testEngine(t)
	if err := e.TryLock(1, "kubernetes:7/lab"); err != nil {
		t.Fatal(err)
	}
	if err := e.TryLock(2, "kubernetes:7/lab"); err == nil {
		t.Fatal("conflicting writer acquired namespace lock")
	}
	if err := e.TryLock(1, "kubernetes:7/lab"); err != nil {
		t.Fatal("owner could not renew", err)
	}
	e.releaseLocks(1)
	if err := e.TryLock(2, "kubernetes:7/lab"); err != nil {
		t.Fatal("released lock not reusable", err)
	}
}

func TestPatchRejectsCredentialAndHostEscapes(t *testing.T) {
	cases := []struct{ resource, patch string }{
		{"secrets", `{"data":{"token":"x"}}`},
		{"deployments", `{"spec":{"template":{"spec":{"hostNetwork":true}}}}`},
		{"deployments", `{"spec":{"template":{"spec":{"serviceAccountName":"admin"}}}}`},
		{"deployments", `{"spec":{"template":{"spec":{"containers":[{"name":"x","securityContext":{"privileged":true}}]}}}}`},
		{"deployments", `{"metadata":{"namespace":"kube-system"},"spec":{"replicas":1}}`},
		{"deployments", `{"spec":{"replicas":10000}}`},
		{"services", `{"spec":{"externalIPs":["1.1.1.1"]}}`},
	}
	for _, tc := range cases {
		if err := validatePatch(tc.resource, []byte(tc.patch)); err == nil {
			t.Errorf("accepted %s %s", tc.resource, tc.patch)
		}
	}
	if err := validatePatch("services", []byte(`{"spec":{"selector":{"app":"cart"},"ports":[{"port":80,"targetPort":8080}]}}`)); err != nil {
		t.Fatal("rejected service repair", err)
	}
}

func TestGuardBacksOff429WithoutRepeatedRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
	}))
	defer server.Close()
	g := NewRequestGuard(time.Millisecond, 2)
	if _, err := g.Do(context.Background(), server.Client(), "GET", server.URL, nil, 0); err == nil {
		t.Fatal("429 accepted")
	}
	if _, err := g.Do(context.Background(), server.Client(), "GET", server.URL, nil, 0); err == nil {
		t.Fatal("backoff not enforced")
	}
	if calls.Load() != 1 {
		t.Fatalf("made %d requests during Retry-After", calls.Load())
	}
}

func TestGuardSharesCachedConcurrentRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	g := NewRequestGuard(time.Millisecond, 2)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, err := g.Do(context.Background(), server.Client(), "GET", server.URL, nil, time.Minute)
			if err != nil || string(body) != `{"status":"ok"}` {
				t.Errorf("body=%s err=%v", body, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("expected one shared request, got %d", calls.Load())
	}
}
