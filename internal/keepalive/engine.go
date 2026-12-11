package keepalive

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var objectName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
var errUnauthorized = errors.New("invalid, expired or revoked capability")

type Engine struct {
	db            *gorm.DB
	mu            sync.Mutex
	sweepMu       sync.Mutex
	sweepRunning  atomic.Bool
	config        Config
	state         State
	guard         *RequestGuard
	http          *http.Client
	gatewayURL    string
	active        map[uint]context.CancelFunc
	health        map[string]bool
	failureCounts map[string]int
	watchCancel   context.CancelFunc
	watchKey      string
	changed       chan struct{}
	secretValues  []string
}

func New(db *gorm.DB, dataDir, gatewayURL string) (*Engine, error) {
	if err := db.AutoMigrate(&Config{}, &State{}, &Worker{}, &Task{}, &ResourceLock{}, &Inventory{}, &Activity{}, &Operation{}); err != nil {
		return nil, err
	}
	e := &Engine{db: db, guard: NewRequestGuard(500*time.Millisecond, 2), gatewayURL: strings.TrimRight(gatewayURL, "/"), http: &http.Client{Transport: &http.Transport{DisableKeepAlives: true, Proxy: http.ProxyFromEnvironment}, Timeout: 12 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}, active: make(map[uint]context.CancelFunc), health: make(map[string]bool), changed: make(chan struct{}, 1)}
	e.config = Config{ID: 1, IntervalSeconds: 30, MaxAttempts: 3, VerificationSuccesses: 3, Namespaces: []string{}, HTTPChecks: []HTTPCheck{}}
	if err := db.FirstOrCreate(&e.config, Config{ID: 1}).Error; err != nil {
		return nil, err
	}
	e.state = State{ID: 1, Mode: "paused"}
	if err := db.FirstOrCreate(&e.state, State{ID: 1}).Error; err != nil {
		return nil, err
	}
	if err := db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS keepalive_one_open_scope ON keepalive_tasks (scope) WHERE status <> 'resolved'").Error; err != nil {
		return nil, err
	}
	e.failureCounts = make(map[string]int)
	e.refreshSecrets()
	// A process death does not prove a remote operation stopped. Keep its lock
	// until expiry and surface the uncertainty instead of silently replaying it.
	db.Model(&Operation{}).Where("status = ?", "running").Updates(map[string]interface{}{"status": "unknown", "message": "Control plane restarted during execution; inspect remote state before retry"})
	return e, nil
}
func (e *Engine) currentConfig() Config { e.mu.Lock(); defer e.mu.Unlock(); return e.config }
func (e *Engine) currentState() State   { e.mu.Lock(); defer e.mu.Unlock(); return e.state }

func (e *Engine) SaveConfig(cfg Config) error {
	if cfg.IntervalSeconds == 0 {
		cfg.IntervalSeconds = 30
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.VerificationSuccesses == 0 {
		cfg.VerificationSuccesses = 3
	}
	if cfg.IntervalSeconds < 5 || cfg.IntervalSeconds > 300 {
		return errors.New("interval_seconds must be between 5 and 300")
	}
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 5 || cfg.VerificationSuccesses < 1 || cfg.VerificationSuccesses > 5 {
		return errors.New("attempts and verification successes must be between 1 and 5")
	}
	if len(cfg.Namespaces) > 20 || len(cfg.HTTPChecks) > 50 {
		return errors.New("P0 supports at most 20 namespaces and 50 functional checks")
	}
	if cfg.KubernetesInstanceID != 0 && len(cfg.Namespaces) == 0 {
		return errors.New("an explicit namespace allowlist is required")
	}
	for _, ns := range cfg.Namespaces {
		if !validNamespace(ns) {
			return fmt.Errorf("invalid or protected namespace: %s", ns)
		}
	}
	if cfg.KubernetesInstanceID != 0 {
		if _, err := e.connection(cfg.KubernetesInstanceID, "kubernetes"); err != nil {
			return err
		}
	}
	if cfg.SSHInstanceID != 0 {
		conn, err := e.connection(cfg.SSHInstanceID, "ssh")
		if err != nil {
			return err
		}
		if conn.Settings["ssh_known_hosts_policy"] != "strict" {
			return errors.New("autonomous SSH requires strict pinned host-key verification")
		}
		if enabled, _ := conn.Settings["allow_adhoc_connections"].(bool); enabled {
			return errors.New("disable SSH ad-hoc connections for autonomous mode")
		}
	}
	seen := map[string]bool{}
	for i := range cfg.HTTPChecks {
		c := &cfg.HTTPChecks[i]
		if c.Name == "" || len(c.Name) > 100 || seen[c.Name] {
			return errors.New("HTTP check names must be nonempty and unique")
		}
		seen[c.Name] = true
		if !validNamespace(c.Namespace) {
			return errors.New("each functional check requires a valid namespace/scope")
		}
		if cfg.KubernetesInstanceID != 0 && !contains(cfg.Namespaces, c.Namespace) {
			return errors.New("functional check namespace is outside Kubernetes allowlist")
		}
		u, err := url.Parse(c.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
			return errors.New("functional check URL must be HTTP(S), without credentials or fragments")
		}
		for key := range u.Query() {
			if sensitiveKey(key) {
				return errors.New("functional check URLs cannot contain credentials")
			}
		}
		if c.MaxLatencyMS < 0 || c.MaxLatencyMS > 12000 {
			return errors.New("latency limit must be between 0 and 12000 milliseconds")
		}
		if len(c.ExpectBody) > 4096 {
			return errors.New("expected body is too long")
		}
	}
	e.sweepMu.Lock()
	defer e.sweepMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.active) > 0 {
		return errors.New("pause autonomous mode and wait for executing operations before changing configuration")
	}
	cfg.ID = 1
	if err := e.db.Save(&cfg).Error; err != nil {
		return err
	}
	e.config = cfg
	e.guard.Clear()
	e.watchKey = ""
	if e.watchCancel != nil {
		e.watchCancel()
	}
	e.refreshSecretsLocked()
	e.noteLocked(0, "configuration", "Monitoring scope saved; discovery will refresh on the next sweep")
	return nil
}
func validNamespace(ns string) bool {
	return dnsName.MatchString(ns) && ns != "kube-system" && ns != "kube-public" && ns != "kube-node-lease"
}
func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
func (e *Engine) connection(id uint, kind string) (*database.ToolInstance, error) {
	var c database.ToolInstance
	if err := e.db.Preload("ToolType").First(&c, id).Error; err != nil {
		return nil, errors.New("configured connector does not exist")
	}
	if !c.Enabled || c.ToolType.Name != kind {
		return nil, fmt.Errorf("connector must be an enabled %s instance", kind)
	}
	return &c, nil
}
func (e *Engine) Control(action string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.state
	switch action {
	case "start":
		if e.config.KubernetesInstanceID == 0 && e.config.SSHInstanceID == 0 && len(e.config.HTTPChecks) == 0 {
			return errors.New("configure at least one infrastructure connector or functional check")
		}
		e.db.Model(&Task{}).Where("status = ? AND attempts < retry_start_attempt + ?", "cancelled", e.config.MaxAttempts).Updates(map[string]interface{}{"status": "pending", "error": "Resumed by operator Start"})
		next.Mode = "running"
		next.HasStarted = true
	case "pause":
		next.Mode = "paused"
	case "emergency_stop":
		next.Mode = "emergency_stopped"
	default:
		return errors.New("unknown control action")
	}
	if err := e.db.Save(&next).Error; err != nil {
		return err
	}
	e.state = next
	if next.Mode != "running" {
		for _, cancel := range e.active {
			cancel()
		}
		e.db.Model(&database.AgentRun{}).Where("scope_uuid IN (?) AND root_skill = ? AND status = ?", e.db.Model(&Task{}).Select("incident_uuid").Where("status = ?", "running"), "keepalive-p0", database.AgentRunStatusRunning).Updates(map[string]interface{}{"status": database.AgentRunStatusSuperseded, "error_message": "Session revoked by " + next.Mode, "completed_at": time.Now()})
		// Revoke first, before a worker can submit another mutation. Accepted
		// remote operations are still tracked separately and may finish.
		e.db.Model(&Task{}).Where("status = ?", "running").Updates(map[string]interface{}{"status": "pending", "token_hash": "", "lease_until": nil, "worker_id": "", "error": "Session revoked by " + next.Mode + "; accepted remote operations may finish"})
		e.db.Model(&Worker{}).Where("task_id <> 0").Updates(map[string]interface{}{"task_id": 0, "status": "online"})
	}
	e.noteLocked(0, "control", next.Mode+"; monitoring remains active after the first Start")
	return nil
}
func (e *Engine) noteLocked(task uint, kind, message string) {
	message = e.redactLocked(limit(message, 12000))
	e.db.Create(&Activity{TaskID: task, Kind: kind, Message: message})
	if task > 0 {
		var incident string
		e.db.Model(&Task{}).Select("incident_uuid").Where("id = ?", task).Scan(&incident)
		if incident != "" {
			var run database.AgentRun
			if e.db.Where("scope_uuid = ? AND root_skill = ?", incident, "keepalive-p0").Order("id DESC").First(&run).Error == nil {
				entry := "\n\n📝 " + time.Now().UTC().Format(time.RFC3339) + " " + kind + "\n" + message + "\n"
				e.db.Model(&run).Update("full_log", gorm.Expr("COALESCE(full_log, '') || ?", entry))
			}
		}
	}
}
func (e *Engine) note(task uint, kind, message string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteLocked(task, kind, message)
}
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func hashToken(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}
func limit(s string, n int) string {
	if len(s) > n {
		return s[:n] + " [truncated]"
	}
	return s
}

func (e *Engine) Status() (map[string]interface{}, error) {
	e.mu.Lock()
	cfg, state := e.config, e.state
	healthy, bad := 0, 0
	for _, ok := range e.health {
		if ok {
			healthy++
		} else {
			bad++
		}
	}
	e.mu.Unlock()
	workers := []Worker{}
	tasks := []Task{}
	inventory := []Inventory{}
	activity := []Activity{}
	ops := []Operation{}
	for _, query := range []struct {
		out   interface{}
		order string
		max   int
	}{{&workers, "created_at DESC", 100}, {&tasks, "created_at DESC", 100}, {&inventory, "kind, namespace, name", 1000}, {&activity, "id DESC", 100}, {&ops, "id DESC", 50}} {
		if err := e.db.Order(query.order).Limit(query.max).Find(query.out).Error; err != nil {
			return nil, err
		}
	}
	activeWorkers := 0
	for i := range workers {
		w := &workers[i]
		if w.Revoked {
			w.Status = "revoked"
		} else if time.Since(w.LastSeen) > 40*time.Second {
			w.Status = "offline"
		} else {
			activeWorkers++
			if w.TaskID != 0 {
				w.Status = "busy"
			} else {
				w.Status = "online"
			}
		}
	}
	var active, resolved int64
	e.db.Model(&Task{}).Where("status <> ?", "resolved").Count(&active)
	e.db.Model(&Task{}).Where("status = ?", "resolved").Count(&resolved)
	var all []Task
	e.db.Where("status = ?", "resolved").Find(&all)
	mttr := 0.0
	for _, t := range all {
		if t.VerifiedAt != nil {
			mttr += t.VerifiedAt.Sub(t.CreatedAt).Seconds()
		}
	}
	if len(all) > 0 {
		mttr /= float64(len(all))
	}
	uptime := 0.0
	if state.TotalSamples > 0 {
		uptime = 100 * float64(state.HealthySamples) / float64(state.TotalSamples)
	}
	return map[string]interface{}{"mode": state.Mode, "config": cfg, "workers": workers, "tasks": tasks, "inventory": inventory, "activity": activity, "operations": ops, "metrics": map[string]interface{}{"healthy_services": healthy, "unhealthy_services": bad, "active_incidents": active, "resolved_incidents": resolved, "active_workers": activeWorkers, "mttr_seconds": mttr, "estimated_uptime": uptime}}, nil
}
func (e *Engine) Connections() ([]map[string]interface{}, error) {
	var rows []database.ToolInstance
	if err := e.db.Preload("ToolType").Where("enabled = ?", true).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []map[string]interface{}{}
	for _, r := range rows {
		if r.ToolType.Name == "ssh" || r.ToolType.Name == "kubernetes" {
			out = append(out, map[string]interface{}{"id": r.ID, "name": r.Name, "logical_name": r.LogicalName, "type": r.ToolType.Name})
		}
	}
	return out, nil
}
func (e *Engine) saveInventory(kind, ns, name string, data database.JSONB) {
	data = sanitize(data).(map[string]interface{})
	row := Inventory{Key: kind + ":" + ns + ":" + name, Kind: kind, Namespace: ns, Name: name, Data: data, UpdatedAt: time.Now()}
	e.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"data", "updated_at"})}).Create(&row)
}
func (e *Engine) signal() {
	select {
	case e.changed <- struct{}{}:
	default:
	}
}
func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	next := time.Time{}
	lastEvent := time.Time{}
	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			if e.watchCancel != nil {
				e.watchCancel()
			}
			for _, cancel := range e.active {
				cancel()
			}
			e.mu.Unlock()
			return
		case <-tick.C:
			e.recoverExpired()
			cfg, state := e.currentConfig(), e.currentState()
			if !state.HasStarted {
				continue
			}
			if time.Now().After(next) {
				e.requestSweep(ctx)
				next = time.Now().Add(time.Duration(cfg.IntervalSeconds) * time.Second)
			}
		case <-e.changed:
			if e.currentState().HasStarted && time.Since(lastEvent) > 5*time.Second {
				e.requestSweep(ctx)
				lastEvent = time.Now()
			}
		}
	}
}
func (e *Engine) scopes(cfg Config) []string {
	set := map[string]bool{}
	for _, ns := range cfg.Namespaces {
		set["namespace:"+ns] = true
	}
	for _, c := range cfg.HTTPChecks {
		set["namespace:"+c.Namespace] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func jsonString(v interface{}) string { b, _ := json.Marshal(v); return string(b) }

// Monitoring must not block lease expiry, cancellation or verification-lock
// renewal. Drop redundant triggers while one shared sweep is already running.
func (e *Engine) requestSweep(ctx context.Context) {
	if !e.sweepRunning.CompareAndSwap(false, true) {
		return
	}
	go func() { defer e.sweepRunning.Store(false); e.Sweep(ctx) }()
}
