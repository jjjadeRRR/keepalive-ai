// Package keepalive adds the P0 recovery loop to Akmatori. Infrastructure
// credentials remain in Akmatori connectors; workers receive leased capabilities.
package keepalive

import (
	"github.com/akmatori/akmatori/internal/database"
	"time"
)

type HTTPCheck struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	Namespace    string `json:"namespace"`
	ExpectBody   string `json:"expect_body"`
	MaxLatencyMS int64  `json:"max_latency_ms"`
}

type Config struct {
	ID                    uint        `gorm:"primaryKey" json:"-"`
	KubernetesInstanceID  uint        `json:"kubernetes_instance_id"`
	SSHInstanceID         uint        `json:"ssh_instance_id"`
	Namespaces            []string    `gorm:"serializer:json;type:text" json:"namespaces"`
	HTTPChecks            []HTTPCheck `gorm:"serializer:json;type:text" json:"http_checks"`
	IntervalSeconds       int         `json:"interval_seconds"`
	MaxAttempts           int         `json:"max_attempts"`
	VerificationSuccesses int         `json:"verification_successes"`
	UpdatedAt             time.Time   `json:"updated_at"`
}

func (Config) TableName() string { return "keepalive_config" }

type State struct {
	ID             uint `gorm:"primaryKey"`
	Mode           string
	HasStarted     bool
	TotalSamples   uint64
	HealthySamples uint64
	UpdatedAt      time.Time
}

func (State) TableName() string { return "keepalive_state" }

type Worker struct {
	ID        string    `gorm:"primaryKey;size:36" json:"id"`
	Name      string    `gorm:"size:100" json:"name"`
	Provider  string    `gorm:"size:40" json:"provider"`
	Model     string    `gorm:"size:128" json:"model"`
	Reasoning string    `gorm:"size:16" json:"reasoning"`
	TokenHash string    `gorm:"uniqueIndex;size:64" json:"-"`
	Status    string    `gorm:"size:20" json:"status"`
	TaskID    uint      `json:"task_id"`
	LastSeen  time.Time `json:"last_seen"`
	Error     string    `gorm:"type:text" json:"error"`
	Revoked   bool      `json:"revoked"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (Worker) TableName() string { return "keepalive_workers" }

type Task struct {
	ID                    uint       `gorm:"primaryKey" json:"id"`
	IncidentUUID          string     `gorm:"size:36;index" json:"incident_uuid"`
	Scope                 string     `gorm:"size:255;index" json:"scope"`
	Status                string     `gorm:"size:20;index" json:"status"`
	Attempts              int        `json:"attempts"`
	RetryStartAttempt     int        `gorm:"not null;default:0" json:"retry_start_attempt"`
	WorkerID              string     `gorm:"size:36;index" json:"worker_id"`
	TokenHash             string     `gorm:"size:64;index" json:"-"`
	LeaseUntil            *time.Time `json:"lease_until"`
	Deadline              *time.Time `json:"deadline"`
	Evidence              string     `gorm:"type:text" json:"evidence"`
	Result                string     `gorm:"type:text" json:"result"`
	Error                 string     `gorm:"type:text" json:"error"`
	SuccessStreak         int        `json:"success_streak"`
	VerifiedAt            *time.Time `json:"verified_at"`
	VerificationStartedAt *time.Time `json:"verification_started_at"`
	NextAttemptAt         *time.Time `json:"next_attempt_at"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

func (Task) TableName() string { return "keepalive_tasks" }

type ResourceLock struct {
	LeaseHash string `gorm:"size:64"`
	Resource  string `gorm:"primaryKey;size:255"`
	TaskID    uint   `gorm:"index"`
	ExpiresAt time.Time
}

func (ResourceLock) TableName() string { return "keepalive_locks" }

type Inventory struct {
	ID        uint           `gorm:"primaryKey" json:"id"`
	Key       string         `gorm:"uniqueIndex;size:255" json:"key"`
	Kind      string         `gorm:"size:40" json:"kind"`
	Namespace string         `gorm:"size:63" json:"namespace"`
	Name      string         `gorm:"size:255" json:"name"`
	Data      database.JSONB `gorm:"type:jsonb" json:"data"`
	UpdatedAt time.Time      `json:"updated_at"`
}

func (Inventory) TableName() string { return "keepalive_inventory" }

type Activity struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	TaskID    uint      `gorm:"index" json:"task_id"`
	Kind      string    `gorm:"size:30" json:"kind"`
	Message   string    `gorm:"type:text" json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

func (Activity) TableName() string { return "keepalive_activity" }

// Operation is a durable audit and minimal rollback journal. Before/After carry
// only fields actually changed by this operation, never a whole baseline.
type Operation struct {
	TargetKind     string    `gorm:"size:40" json:"target_kind"`
	BeforeFailures int       `json:"before_failures"`
	ID             uint      `gorm:"primaryKey" json:"id"`
	TaskID         uint      `gorm:"index" json:"task_id"`
	Resource       string    `gorm:"size:255" json:"resource"`
	Kind           string    `gorm:"size:40" json:"kind"`
	Namespace      string    `gorm:"size:63" json:"namespace"`
	Name           string    `gorm:"size:255" json:"name"`
	Status         string    `gorm:"size:30" json:"status"`
	Patch          string    `gorm:"type:text" json:"-"`
	Before         string    `gorm:"type:text" json:"-"`
	After          string    `gorm:"type:text" json:"-"`
	Message        string    `gorm:"type:text" json:"message"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (Operation) TableName() string { return "keepalive_operations" }

type Lease struct {
	ID             uint   `json:"id"`
	IncidentUUID   string `json:"incident_uuid"`
	Prompt         string `json:"prompt"`
	Token          string `json:"token"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

type ObserveRequest struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Name      string `json:"name"`
	Host      string `json:"host"`
	Command   string `json:"command"`
	CheckName string `json:"check_name"`
}

type RepairRequest struct {
	Kind      string                 `json:"kind"`
	Namespace string                 `json:"namespace"`
	Resource  string                 `json:"resource"`
	Name      string                 `json:"name"`
	Patch     map[string]interface{} `json:"patch"`
	Host      string                 `json:"host"`
	Command   string                 `json:"command"`
	Reason    string                 `json:"reason"`
}
