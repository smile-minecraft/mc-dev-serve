package api

import "strings"

// Instance management routes. The daemon serves POST/GET on InstancesPath and
// the per-instance actions below InstancePathPrefix.
const (
	InstancesPath      = "/api/v1/instances"
	InstancePathPrefix = "/api/v1/instances/"

	InstanceDeployAction = "deploy"
	InstanceResetAction  = "reset"
	InstanceStopAction   = "stop"
)

// InstancePath returns the route of one instance.
func InstancePath(id string) string {
	return InstancePathPrefix + id
}

// InstanceActionPath returns the route of one instance action, for example
// /api/v1/instances/paper-1/reset.
func InstanceActionPath(id, action string) string {
	return InstancePathPrefix + id + "/" + action
}

// Instance lifecycle states reported by the daemon.
const (
	InstanceStateStarting = "starting"
	InstanceStateRunning  = "running"
	InstanceStateStopping = "stopping"
	InstanceStateStopped  = "stopped"
	InstanceStateFailed   = "failed"
)

// Deploy strategies.
const (
	// DeployStrategyReload asks the running server to reload the artifact.
	DeployStrategyReload = "reload"
	// DeployStrategyRestart performs a fast incremental restart.
	DeployStrategyRestart = "restart"
)

// Deploy artifact kinds.
const (
	// DeployKindPlugin installs the artifact into the plugins directory.
	DeployKindPlugin = "plugin"
	// DeployKindCore replaces the core artifact of the instance.
	DeployKindCore = "core"
)

// ResourceQuota is the per-instance resource budget the daemon enforces.
type ResourceQuota struct {
	// MemoryMB is the heap limit; it is always concrete, never unbounded.
	MemoryMB int `json:"memoryMb"`
	// CPUs is the processor budget.
	CPUs int `json:"cpus"`
	// JVMArgs lists the JVM flags that enforce the quota (JVM cores only).
	JVMArgs []string `json:"jvmArgs,omitempty"`
	// Env lists the environment overrides that carry the quota to non-JVM cores.
	Env []string `json:"env,omitempty"`
}

// InstanceMetrics is a point-in-time CPU/RAM reading of one instance process.
type InstanceMetrics struct {
	PID        int     `json:"pid"`
	CPUPercent float64 `json:"cpuPercent"`
	RAMBytes   uint64  `json:"ramBytes"`
	RAMMB      float64 `json:"ramMb"`
}

// InstanceView is the state of one instance as reported by the daemon.
type InstanceView struct {
	ID        string          `json:"id"`
	Core      string          `json:"core"`
	Version   string          `json:"version,omitempty"`
	Build     string          `json:"build,omitempty"`
	State     string          `json:"state"`
	Port      int             `json:"port"`
	RconPort  int             `json:"rconPort,omitempty"`
	Directory string          `json:"directory"`
	Seed      string          `json:"seed,omitempty"`
	PID       int             `json:"pid"`
	Quota     ResourceQuota   `json:"quota"`
	Metrics   InstanceMetrics `json:"metrics"`
	StartedAt string          `json:"startedAt,omitempty"`
	StoppedAt string          `json:"stoppedAt,omitempty"`
	// LastRestoreMs is the measured duration of the last world reset.
	LastRestoreMs float64 `json:"lastRestoreMs,omitempty"`
	Error         string  `json:"error,omitempty"`
}

// WorldOptions overrides the deterministic test-world defaults of one
// instance. Every field is optional; unset fields keep the deterministic
// default (fixed seed, random spawning and the weather cycle turned off).
type WorldOptions struct {
	Seed               *string `json:"seed,omitempty"`
	WorldName          *string `json:"worldName,omitempty"`
	RconPassword       *string `json:"rconPassword,omitempty"`
	OnlineMode         *bool   `json:"onlineMode,omitempty"`
	SpawnMonsters      *bool   `json:"spawnMonsters,omitempty"`
	SpawnAnimals       *bool   `json:"spawnAnimals,omitempty"`
	SpawnNPCs          *bool   `json:"spawnNpcs,omitempty"`
	GenerateStructures *bool   `json:"generateStructures,omitempty"`
	WeatherCycle       *bool   `json:"weatherCycle,omitempty"`
	MobSpawning        *bool   `json:"mobSpawning,omitempty"`
	RandomTickSpeed    *int    `json:"randomTickSpeed,omitempty"`
}

// StartInstanceRequest starts one isolated instance. An empty ID lets the
// daemon derive one from the core name.
type StartInstanceRequest struct {
	ID       string        `json:"id,omitempty"`
	Core     string        `json:"core"`
	Version  string        `json:"version,omitempty"`
	Build    string        `json:"build,omitempty"`
	Port     int           `json:"port,omitempty"`
	RconPort int           `json:"rconPort,omitempty"`
	MemoryMB int           `json:"memoryMb,omitempty"`
	CPUs     int           `json:"cpus,omitempty"`
	World    *WorldOptions `json:"world,omitempty"`
}

// ListInstancesResponse is returned by GET /api/v1/instances.
type ListInstancesResponse struct {
	Instances []InstanceView `json:"instances"`
	Total     int            `json:"total"`
}

// DeployRequest installs an artifact into an instance. The payload arrives
// either as base64 content (JSON or multipart uploads) or as a path to a file
// the daemon can read.
type DeployRequest struct {
	Kind     string `json:"kind,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	Filename string `json:"filename,omitempty"`
	// Content is the base64-encoded artifact payload.
	Content string `json:"content,omitempty"`
	// Path points at a file inside the daemon work or cache directory.
	Path string `json:"path,omitempty"`
	// Command overrides the console command sent for the reload strategy.
	Command string `json:"command,omitempty"`
}

// DeployResult reports what a deployment did.
type DeployResult struct {
	Kind      string `json:"kind"`
	Strategy  string `json:"strategy"`
	Filename  string `json:"filename"`
	Path      string `json:"path"`
	Bytes     int    `json:"bytes"`
	SHA256    string `json:"sha256,omitempty"`
	Command   string `json:"command,omitempty"`
	Reloaded  bool   `json:"reloaded"`
	Restarted bool   `json:"restarted"`
}

// DeployResponse is returned by POST /api/v1/instances/{id}/deploy.
type DeployResponse struct {
	Instance InstanceView `json:"instance"`
	Deployed DeployResult `json:"deployed"`
}

// ResetResponse is returned by POST /api/v1/instances/{id}/reset.
type ResetResponse struct {
	Instance InstanceView `json:"instance"`
	// RestoreDurationMs is the measured time the clean snapshot restore took.
	RestoreDurationMs float64 `json:"restoreDurationMs"`
	RestoredAt        string  `json:"restoredAt"`
}

// NormalizeAction lowercases an action segment of an instance route.
func NormalizeAction(action string) string {
	return strings.ToLower(strings.TrimSpace(action))
}
