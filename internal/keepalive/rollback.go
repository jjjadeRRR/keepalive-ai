package keepalive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// rollbackOperation is called only by the independent verifier after evidence
// of regression. It checks the current values of every touched field and uses
// the current resourceVersion. Unrelated or concurrent changes are preserved.
func (e *Engine) rollbackOperation(parent context.Context, id uint) error {
	var op Operation
	if err := e.db.First(&op, id).Error; err != nil {
		return err
	}
	e.mu.Lock()
	if e.state.Mode != "running" {
		e.mu.Unlock()
		return errors.New("rollback blocked by autonomous mode control")
	}
	var task Task
	if err := e.db.First(&task, op.TaskID).Error; err != nil {
		e.mu.Unlock()
		return err
	}
	if task.Status != "verifying" || op.Status != "completed" || op.Kind != "kubernetes_patch" {
		e.mu.Unlock()
		return errors.New("operation is not eligible for rollback")
	}
	if _, busy := e.active[task.ID]; busy {
		e.mu.Unlock()
		return errors.New("mutation is still executing")
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	e.active[task.ID] = cancel
	e.mu.Unlock()
	defer func() { cancel(); e.mu.Lock(); delete(e.active, task.ID); e.mu.Unlock() }()
	if !e.allowedNamespace(op.Namespace) || task.Scope != "namespace:"+op.Namespace {
		return errors.New("rollback outside incident scope")
	}
	if err := e.TryLock(task.ID, fmt.Sprintf("kubernetes:%d/%s", e.currentConfig().KubernetesInstanceID, op.Namespace)); err != nil {
		return err
	}
	current, err := e.kubeRead(ctx, op.Namespace, op.TargetKind, op.Name, 0)
	if err != nil {
		return err
	}
	var shape, expected, reverse interface{}
	if json.Unmarshal([]byte(op.Patch), &shape) != nil || json.Unmarshal([]byte(op.After), &expected) != nil || json.Unmarshal([]byte(op.Before), &reverse) != nil {
		return errors.New("invalid rollback journal")
	}
	if protectedObject(current) {
		return errors.New("rollback blocked by current resource protection")
	}
	if !reflect.DeepEqual(project(current, shape), expected) {
		return errors.New("rollback refused: touched fields were independently changed")
	}
	patch, ok := reverse.(map[string]interface{})
	if !ok {
		return errors.New("invalid reverse patch")
	}
	if err := validateWorkloadAuthority(current, patch); err != nil {
		return err
	}
	rv := textValue(nested(current, "metadata", "resourceVersion"))
	if rv == "" {
		return errors.New("rollback requires resourceVersion")
	}
	patch["metadata"] = map[string]interface{}{"resourceVersion": rv}
	path, err := resourcePath(op.Namespace, op.TargetKind, op.Name)
	if err != nil {
		return err
	}
	k, err := e.kube()
	if err != nil {
		return err
	}
	defer k.close()
	journal := Operation{TaskID: task.ID, Kind: "rollback", TargetKind: op.TargetKind, Resource: op.Resource, Namespace: op.Namespace, Name: op.Name, Status: "running", Message: fmt.Sprintf("Reversing operation %d after independently verified regression", op.ID)}
	if err = e.db.Create(&journal).Error; err != nil {
		return err
	}
	_, err = e.guard.Do(ctx, k.http, "PATCH", k.base+path, []byte(jsonString(patch)), 0)
	if err != nil {
		e.db.Model(&journal).Updates(map[string]interface{}{"status": "unknown", "message": "Rollback outcome uncertain: " + err.Error()})
		return err
	}
	e.db.Model(&journal).Update("status", "completed")
	e.db.Model(&op).Update("status", "rolled_back")
	e.guard.Clear()
	e.note(task.ID, "rollback", journal.Message+"; independent checks will run again")
	return nil
}
func (e *Engine) maybeRollback(ctx context.Context, scope string, failures int) {
	var task Task
	if e.db.Where("scope = ? AND status = ?", scope, "verifying").First(&task).Error != nil || task.VerificationStartedAt == nil || time.Since(*task.VerificationStartedAt) < 45*time.Second {
		return
	}
	var op Operation
	if e.db.Where("task_id = ? AND kind = ? AND status = ?", task.ID, "kubernetes_patch", "completed").Order("id DESC").First(&op).Error != nil || failures <= op.BeforeFailures {
		return
	}
	if err := e.rollbackOperation(ctx, op.ID); err != nil {
		e.note(task.ID, "rollback_refused", err.Error())
		return
	}
	e.db.Model(&task).Updates(map[string]interface{}{"success_streak": 0, "verification_started_at": time.Now(), "error": "Regressive change rolled back; verifying current state"})
}
