// Package api defines the JSON protocol types and route constants shared by
// the mc-dev-serve daemon and its command-line client.
package api

const (
	HealthPath = "/healthz"
	InfoPath   = "/api/v1/info"

	StatusOK       = "ok"
	StatusDegraded = "degraded"
)

// MountStatus describes the state of a container mount required by the daemon.
type MountStatus struct {
	Path     string `json:"path"`
	Exists   bool   `json:"exists"`
	Writable bool   `json:"writable"`
	IsTmpfs  bool   `json:"isTmpfs"`
	Error    string `json:"error,omitempty"`
}

// Mounts reports both the shared cache volume and the ephemeral work directory.
type Mounts struct {
	Cache MountStatus `json:"cache"`
	Work  MountStatus `json:"work"`
}

// HealthResponse is returned by GET /healthz.
type HealthResponse struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	GoVersion     string `json:"goVersion"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	UptimeSeconds int64  `json:"uptimeSeconds"`
	Mounts        Mounts `json:"mounts"`
}

// InfoResponse is returned by GET /api/v1/info.
type InfoResponse struct {
	Version   string `json:"version"`
	GoVersion string `json:"goVersion"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Addr      string `json:"addr"`
	CacheDir  string `json:"cacheDir"`
	WorkDir   string `json:"workDir"`
	StartedAt string `json:"startedAt"`
}

// ErrorResponse is returned for daemon errors.
type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
