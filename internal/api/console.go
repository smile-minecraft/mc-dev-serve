package api

// Console control and log inspection routes. The per-instance actions are
// served below InstancePathPrefix.
const (
	// InstanceExecAction runs one console command on an instance.
	InstanceExecAction = "exec"
	// InstanceLogsAction returns the compact diagnostic summary of one log.
	InstanceLogsAction = "logs"

	// DiagnosticsParsePath parses build output or a log file on demand.
	DiagnosticsParsePath = "/api/v1/diagnostics/parse"
)

// Console transports accepted by the exec endpoint.
const (
	TransportAuto  = "auto"
	TransportStdin = "stdin"
	TransportRcon  = "rcon"
	TransportMSMP  = "msmp"
)

// DiagnosticFrame is one stack frame of a diagnostic.
type DiagnosticFrame struct {
	Class  string `json:"class,omitempty"`
	Method string `json:"method,omitempty"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
}

// Diagnostic is one structured finding of a log or a build output. It always
// carries the location a caller needs to jump to the source, never the raw log.
type Diagnostic struct {
	Kind     string            `json:"kind"`
	Severity string            `json:"severity"`
	Summary  string            `json:"summary"`
	File     string            `json:"file,omitempty"`
	Line     int               `json:"line,omitempty"`
	Column   int               `json:"column,omitempty"`
	Frames   []DiagnosticFrame `json:"frames,omitempty"`
	// Count is how often the same finding repeated in the input.
	Count int `json:"count"`
	// FirstLine is the 1-based input line where the finding was first seen.
	FirstLine int `json:"firstLine,omitempty"`
}

// ExecRequest runs one console command on an instance.
type ExecRequest struct {
	// Command is the console command, with or without a leading slash.
	Command string `json:"command"`
	// Transport selects the backend; empty and "auto" follow the core.
	Transport string `json:"transport,omitempty"`
	// Timeout bounds the command, for example "5s"; empty selects the default.
	Timeout string `json:"timeout,omitempty"`
}

// ExecResponse is returned by POST /api/v1/instances/{id}/exec.
type ExecResponse struct {
	Instance   string  `json:"instance"`
	Transport  string  `json:"transport"`
	Command    string  `json:"command"`
	Output     string  `json:"output"`
	DurationMs float64 `json:"durationMs"`
}

// LogsResponse is returned by GET /api/v1/instances/{id}/logs. It carries the
// ranked Top-N diagnostic summary plus the path of the raw log, so a caller
// reads the raw lines on demand instead of through the API.
type LogsResponse struct {
	Instance         string         `json:"instance"`
	RawLogPath       string         `json:"rawLogPath"`
	Since            string         `json:"since,omitempty"`
	TotalLines       int            `json:"totalLines"`
	FilteredLines    int            `json:"filteredLines"`
	Diagnostics      []Diagnostic   `json:"diagnostics"`
	TotalDiagnostics int            `json:"totalDiagnostics"`
	NoiseLines       int            `json:"noiseLines"`
	Counts           map[string]int `json:"counts,omitempty"`
	Truncated        bool           `json:"truncated"`
	// Tail carries the last raw lines, and only when the caller asked for them.
	Tail          []string `json:"tail,omitempty"`
	TailTruncated bool     `json:"tailTruncated,omitempty"`
}

// DiagnosticsParseRequest asks the daemon to parse build output or a log.
type DiagnosticsParseRequest struct {
	// Text is build output or log text to parse directly.
	Text string `json:"text,omitempty"`
	// Path is a build output or log file inside the daemon work or cache dir.
	Path string `json:"path,omitempty"`
	// TopN caps the returned diagnostics; zero selects the parser default.
	TopN int `json:"topN,omitempty"`
	// TailLines returns the last N raw lines when it is positive.
	TailLines int `json:"tailLines,omitempty"`
}

// DiagnosticsParseResponse is returned by POST /api/v1/diagnostics/parse.
type DiagnosticsParseResponse struct {
	SourcePath       string         `json:"sourcePath,omitempty"`
	Diagnostics      []Diagnostic   `json:"diagnostics"`
	TotalDiagnostics int            `json:"totalDiagnostics"`
	TotalLines       int            `json:"totalLines"`
	NoiseLines       int            `json:"noiseLines"`
	Counts           map[string]int `json:"counts,omitempty"`
	Truncated        bool           `json:"truncated"`
	Tail             []string       `json:"tail,omitempty"`
	TailTruncated    bool           `json:"tailTruncated,omitempty"`
}
