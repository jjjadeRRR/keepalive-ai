package keepalive

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func (e *Engine) Sweep(ctx context.Context) {
	// A watch event and the periodic timer must never produce two overlapping
	// inventory scans or advance verification twice with the same observation.
	e.sweepMu.Lock()
	defer e.sweepMu.Unlock()
	cfg := e.currentConfig()
	e.ensureWatch(ctx, cfg)
	evidence := map[string][]string{}
	healthy := map[string]bool{}
	failures := map[string]int{}
	for _, scope := range e.scopes(cfg) {
		healthy[scope] = true
	}
	if cfg.KubernetesInstanceID != 0 {
		for _, ns := range cfg.Namespaces {
			scope := "namespace:" + ns
			for _, resource := range []string{"pods", "deployments", "statefulsets", "services", "endpoints"} {
				// These are fresh shared checks, not per-agent polling. No readiness
				// decision is based on a response cached before the latest repair.
				data, err := e.kubeRead(ctx, ns, resource, "", 0)
				if err != nil {
					healthy[scope] = false
					failures[scope]++
					evidence[scope] = append(evidence[scope], resource+": "+err.Error())
					continue
				}
				for _, v := range items(data) {
					obj, ok := v.(map[string]interface{})
					if !ok {
						continue
					}
					e.inventoryObject(resource, ns, obj)
					if reason := objectFailure(resource, obj); reason != "" {
						healthy[scope] = false
						failures[scope]++
						evidence[scope] = append(evidence[scope], reason)
					}
				}
			}
			if len(evidence[scope]) == 0 {
				evidence[scope] = []string{"Kubernetes workloads are Ready; rollouts match observed generation"}
			}
		}
	}
	for _, check := range cfg.HTTPChecks {
		ok, msg := e.checkHTTP(ctx, check, 0)
		scope := "namespace:" + check.Namespace
		if !ok {
			healthy[scope] = false
			failures[scope]++
		}
		evidence[scope] = append(evidence[scope], msg)
		e.saveInventory("http", check.Namespace, check.Name, database.JSONB{"url": check.URL, "healthy": ok, "evidence": msg, "expected_body": check.ExpectBody, "max_latency_ms": check.MaxLatencyMS})
	}
	if cfg.SSHInstanceID != 0 {
		result, err := e.sshCall(ctx, nil, "ssh.get_server_info", "", "")
		if err != nil {
			healthy["ssh"] = false
			evidence["ssh"] = []string{err.Error()}
		} else {
			healthy["ssh"] = true
			evidence["ssh"] = []string{limit(result, 8000)}
			e.saveInventory("ssh", "", "configured-hosts", database.JSONB{"result": result})
		}
	}
	e.mu.Lock()
	e.failureCounts = failures
	e.mu.Unlock()
	for scope, ok := range healthy {
		if !ok {
			e.maybeRollback(ctx, scope, failures[scope])
		}
		if err := e.recordHealth(scope, ok, strings.Join(evidence[scope], "\n")); err != nil {
			e.note(0, "monitor_error", err.Error())
		}
	}
}
func objectFailure(resource string, obj map[string]interface{}) string {
	if protectedObject(obj) {
		return ""
	}
	name := textValue(nested(obj, "metadata", "name"))
	if nested(obj, "metadata", "deletionTimestamp") != nil {
		return ""
	}
	switch resource {
	case "pods":
		phase := textValue(nested(obj, "status", "phase"))
		if phase == "Succeeded" {
			return ""
		}
		statuses, _ := nested(obj, "status", "containerStatuses").([]interface{})
		for _, v := range statuses {
			m, _ := v.(map[string]interface{})
			reason := textValue(nested(m, "state", "waiting", "reason"))
			if reason != "" {
				return "Pod " + name + ": " + reason
			}
			reason = textValue(nested(m, "state", "terminated", "reason"))
			if reason != "" && reason != "Completed" {
				return "Pod " + name + ": " + reason
			}
		}
		conditions, _ := nested(obj, "status", "conditions").([]interface{})
		for _, v := range conditions {
			c, _ := v.(map[string]interface{})
			if c["type"] == "Ready" && c["status"] == "True" && phase == "Running" {
				return ""
			}
		}
		return "Pod " + name + " is not Ready (" + phase + ")"
	case "endpoints":
		subsets, _ := obj["subsets"].([]interface{})
		for _, v := range subsets {
			m, _ := v.(map[string]interface{})
			addresses, _ := m["addresses"].([]interface{})
			if len(addresses) > 0 {
				return ""
			}
		}
		return "Endpoints " + name + " has no Ready backend addresses"
	case "deployments", "statefulsets":
		desired := number(nested(obj, "spec", "replicas"))
		if desired == 0 {
			return ""
		}
		ready := number(nested(obj, "status", "readyReplicas"))
		generation := number(nested(obj, "metadata", "generation"))
		observed := number(nested(obj, "status", "observedGeneration"))
		if ready < desired || observed < generation {
			return fmt.Sprintf("%s %s rollout/readiness: %.0f/%.0f ready, generation %.0f/%.0f", resource, name, ready, desired, observed, generation)
		}
		if resource == "deployments" && number(nested(obj, "status", "updatedReplicas")) < desired {
			return "Deployment " + name + " rollout has not updated all replicas"
		}
		if resource == "statefulsets" {
			current, update := nested(obj, "status", "currentRevision"), nested(obj, "status", "updateRevision")
			if current != nil && update != nil && current != update {
				return "StatefulSet " + name + " rollout revisions differ"
			}
		}
	}
	return ""
}
func (e *Engine) checkHTTP(ctx context.Context, c HTTPCheck, ttl time.Duration) (bool, string) {
	raw, duration, err := e.guard.DoTimed(ctx, e.http, "GET", c.URL, nil, ttl)
	elapsed := duration.Milliseconds()
	if err != nil {
		return false, fmt.Sprintf("HTTP %s: %s", c.Name, err.Error())
	}
	if c.ExpectBody != "" && !strings.Contains(string(raw), c.ExpectBody) {
		return false, fmt.Sprintf("HTTP %s: unexpected functional response", c.Name)
	}
	if c.MaxLatencyMS > 0 && elapsed > c.MaxLatencyMS {
		return false, fmt.Sprintf("HTTP %s: latency %dms exceeds %dms", c.Name, elapsed, c.MaxLatencyMS)
	}
	return true, fmt.Sprintf("HTTP %s: functional check passed in %dms", c.Name, elapsed)
}

func (e *Engine) recordHealth(scope string, healthy bool, evidence string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.health[scope] = healthy
	evidence = e.redactLocked(limit(evidence, 24000))
	e.state.TotalSamples++
	if healthy {
		e.state.HealthySamples++
	}
	e.db.Model(&State{}).Where("id = ?", 1).Updates(map[string]interface{}{"total_samples": e.state.TotalSamples, "healthy_samples": e.state.HealthySamples})
	var task Task
	err := e.db.Where("scope = ? AND status <> ?", scope, "resolved").First(&task).Error
	if err == gorm.ErrRecordNotFound {
		if healthy {
			return nil
		}
		now := time.Now()
		incID := uuid.NewString()
		task = Task{IncidentUUID: incID, Scope: scope, Status: "pending", Evidence: evidence}
		err = e.db.Transaction(func(tx *gorm.DB) error {
			inc := database.Incident{UUID: incID, Source: "keepalive", SourceID: scope, SourceKind: database.IncidentSourceKindAlert, SourceUUID: "keepalive-p0", Title: limit("KEEPALIVE: "+scope, 255), Status: database.IncidentStatusPending, Context: database.JSONB{"scope": scope, "evidence": evidence, "severity": "high"}, StartedAt: now}
			if err := tx.Create(&inc).Error; err != nil {
				return err
			}
			alert := database.Alert{UUID: uuid.NewString(), IncidentUUID: incID, Status: database.AlertStatusFiring, SourceUUID: "keepalive-p0", SourceFingerprint: scope, AlertName: "Functional availability / workload anomaly", TargetHost: scope, FiredAt: now, LastSeenAt: &now, RawPayload: database.JSONB{"evidence": evidence}}
			if err := tx.Create(&alert).Error; err != nil {
				return err
			}
			return tx.Create(&task).Error
		})
		if err == nil {
			e.noteLocked(task.ID, "detected", evidence)
		}
		return err
	}
	if err != nil {
		return err
	}
	e.db.Model(&task).Update("evidence", evidence)
	if !healthy {
		e.db.Model(&task).Update("success_streak", 0)
		now := time.Now()
		e.db.Model(&database.Alert{}).Where("incident_uuid = ? AND status = ?", task.IncidentUUID, database.AlertStatusFiring).Update("last_seen_at", now)
		if task.Status == "verifying" && task.VerificationStartedAt != nil && time.Since(*task.VerificationStartedAt) > 60*time.Second {
			status := "pending"
			if task.Attempts-task.RetryStartAttempt >= e.config.MaxAttempts {
				status = "blocked"
			}
			retry := now.Add(15 * time.Second)
			e.db.Model(&task).Updates(map[string]interface{}{"status": status, "error": "Independent verification still fails after the rollout settling window", "next_attempt_at": retry, "token_hash": ""})
			e.noteLocked(task.ID, "verification_failed", evidence)
			e.releaseLocks(task.ID)
		}
		return nil
	}
	if task.Status == "verifying" || task.Status == "pending" || task.Status == "blocked" || task.Status == "cancelled" {
		streak := task.SuccessStreak + 1
		if streak < e.config.VerificationSuccesses {
			return e.db.Model(&task).Update("success_streak", streak).Error
		}
		if _, busy := e.active[task.ID]; busy {
			return nil
		}
		now := time.Now()
		err = e.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&task).Updates(map[string]interface{}{"status": "resolved", "success_streak": streak, "verified_at": now, "token_hash": "", "lease_until": nil, "error": ""}).Error; err != nil {
				return err
			}
			if err := tx.Model(&database.Incident{}).Where("uuid = ?", task.IncidentUUID).Updates(map[string]interface{}{"status": database.IncidentStatusClosed, "result_status": "resolved", "closed_reason": "keepalive_verified", "completed_at": now, "resolved_at": now}).Error; err != nil {
				return err
			}
			if err := tx.Model(&database.Alert{}).Where("incident_uuid = ?", task.IncidentUUID).Updates(map[string]interface{}{"status": database.AlertStatusResolved, "resolved_at": now, "resolved_by": database.AlertResolvedBySource}).Error; err != nil {
				return err
			}
			return tx.Model(&database.AgentRun{}).Where("scope_uuid = ?", task.IncidentUUID).Update("outcome", database.AgentRunOutcomeResolved).Error
		})
		if err == nil {
			e.releaseLocks(task.ID)
			e.noteLocked(task.ID, "resolved", fmt.Sprintf("Independent functional/readiness verification passed %d consecutive times", streak))
		}
		return err
	}
	return nil
}

func (e *Engine) ensureWatch(parent context.Context, cfg Config) {
	if cfg.KubernetesInstanceID == 0 {
		return
	}
	key := fmt.Sprintf("%d:%s", cfg.KubernetesInstanceID, strings.Join(cfg.Namespaces, ","))
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.watchKey == key {
		return
	}
	if e.watchCancel != nil {
		e.watchCancel()
	}
	ctx, cancel := context.WithCancel(parent)
	e.watchCancel = cancel
	e.watchKey = key
	for _, ns := range cfg.Namespaces {
		go e.watchPods(ctx, ns)
	}
}
func (e *Engine) watchPods(ctx context.Context, ns string) {
	delay := 5 * time.Second
	for ctx.Err() == nil {
		err := e.watchOnce(ctx, ns)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			e.note(0, "watch", fmt.Sprintf("Pod watch for %s reconnecting after %s: %s", ns, delay, err))
			if delay < 60*time.Second {
				delay *= 2
			}
		} else {
			delay = 5 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (e *Engine) watchOnce(ctx context.Context, ns string) error {
	k, err := e.kube()
	if err != nil {
		return err
	}
	defer k.close()
	// Watch one namespace, bounded duration and objects; a periodic fresh list
	// remains authoritative after disconnects / expired resourceVersion (410).
	k.http.Timeout = 250 * time.Second
	resp, err := e.guard.OpenWatch(ctx, k.http, k.base+"/api/v1/namespaces/"+ns+"/pods?watch=true&allowWatchBookmarks=true&timeoutSeconds=240")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 8192), 256*1024)
	for scanner.Scan() {
		var event struct {
			Type   string                 `json:"type"`
			Object map[string]interface{} `json:"object"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			return fmt.Errorf("invalid watch event")
		}
		if event.Type == "ERROR" {
			return fmt.Errorf("watch resourceVersion expired or server error")
		}
		if event.Type == "BOOKMARK" {
			continue
		}
		e.inventoryObject("pods", ns, event.Object)
		e.signal()
	}
	return scanner.Err()
}
