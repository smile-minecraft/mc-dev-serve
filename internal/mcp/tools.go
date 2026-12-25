package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
)

// Tool names exposed over MCP. They mirror the thin CLI commands one to one.
const (
	ToolStart  = "dev_serve_start"
	ToolList   = "dev_serve_list"
	ToolDeploy = "dev_serve_deploy"
	ToolExec   = "dev_serve_exec"
	ToolLogs   = "dev_serve_logs"
	ToolReset  = "dev_serve_reset"
	ToolDiff   = "dev_serve_diff"
	ToolBench  = "dev_serve_bench"
)

// callToolResult is the MCP CallToolResult.
type callToolResult struct {
	Content           []textContent `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

// textContent is one MCP text content block.
type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolsListResult is the MCP ListToolsResult.
type toolsListResult struct {
	Tools []toolDefinition `json:"tools"`
}

// toolDefinition is one MCP Tool.
type toolDefinition struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	InputSchema inputSchema `json:"inputSchema"`
}

// inputSchema is the JSON Schema of one tool.
type inputSchema struct {
	Type                 string                    `json:"type"`
	Properties           map[string]schemaProperty `json:"properties"`
	Required             []string                  `json:"required,omitempty"`
	AdditionalProperties bool                      `json:"additionalProperties"`
}

// schemaProperty is one property of a tool input schema.
type schemaProperty struct {
	Type        string          `json:"type"`
	Description string          `json:"description,omitempty"`
	Enum        []string        `json:"enum,omitempty"`
	Items       *schemaProperty `json:"items,omitempty"`
	Minimum     *int            `json:"minimum,omitempty"`
}

// paramError marks an argument validation failure, which the server answers
// with a JSON-RPC invalid-params error instead of a tool result.
type paramError struct {
	msg string
}

func (e *paramError) Error() string { return e.msg }

func paramErrorf(format string, args ...any) error {
	return &paramError{msg: fmt.Sprintf(format, args...)}
}

// minZero is shared by the schema properties that reject negative numbers.
var minZero = 0

// toolDefinitions lists the tools in a stable order.
func (s *Server) toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name: ToolStart,
			Description: "Start one isolated Minecraft server instance inside the sandbox container. " +
				"Each instance gets its own directory, port, memory limit and CPU quota. " +
				"Optional local plugin files are uploaded and deployed right after the server reports running. " +
				"An optional local resource pack (an mc-asset manifest.json or .zip) is hosted by the daemon " +
				"and written into server.properties before the server starts. " +
				"Returns the compact instance summary plus the deployments it performed.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"core":     {Type: "string", Description: "Server core to run.", Enum: []string{"paper", "purpur", "vanilla", "pumpkin"}},
					"id":       {Type: "string", Description: "Instance id; derived from the core when empty."},
					"version":  {Type: "string", Description: "Core version, for example 1.21.4; empty selects the latest."},
					"build":    {Type: "string", Description: "Core build number; empty selects the latest."},
					"port":     {Type: "integer", Description: "Server port; zero allocates a free port.", Minimum: &minZero},
					"memoryMb": {Type: "integer", Description: "Heap limit in MB, enforced as -Xmx on JVM cores.", Minimum: &minZero},
					"cpus":     {Type: "integer", Description: "CPU quota of the instance.", Minimum: &minZero},
					"seed":     {Type: "string", Description: "World seed; empty keeps the deterministic test seed."},
					"pack": {
						Type: "string",
						Description: "Local mc-asset resource pack manifest.json or .zip the daemon hosts for the instance " +
							"and writes into server.properties.",
					},
					"plugins": {
						Type:        "array",
						Description: "Local plugin files uploaded and deployed after start.",
						Items:       &schemaProperty{Type: "string", Description: "Path of a local plugin file."},
					},
				},
				Required:             []string{"core"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolList,
			Description: "List every instance the daemon currently knows about with its core, state, port, " +
				"pid and resource quota. Returns the compact instance summaries and the total count.",
			InputSchema: inputSchema{
				Type:                 "object",
				Properties:           map[string]schemaProperty{},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolDeploy,
			Description: "Upload one local artifact (a plugin jar, a core or an mc-asset resource pack manifest) into " +
				"an instance and install it. The reload strategy asks the running server to pick the artifact up, " +
				"the restart strategy restarts the instance incrementally. A pack is hosted by the daemon and its URL " +
				"and SHA-1 are written into server.properties. Returns what was installed and how it took effect.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"instance": {Type: "string", Description: "Target instance id."},
					"file":     {Type: "string", Description: "Path of the local artifact to upload."},
					"filename": {Type: "string", Description: "Name to store the artifact under; defaults to the local file name."},
					"kind":     {Type: "string", Description: "Artifact kind.", Enum: []string{"plugin", "core", "pack"}},
					"strategy": {Type: "string", Description: "How the running server takes the artifact.", Enum: []string{"reload", "restart"}},
					"command":  {Type: "string", Description: "Console command sent for the reload strategy; empty uses the core default."},
				},
				Required:             []string{"instance", "file"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolExec,
			Description: "Run one console command on a running instance and return its captured output. " +
				"The auto transport follows the core (RCON for JVM cores, MSMP for pumpkin, stdin as the fallback). " +
				"Use it for /tick freeze, /tick step and every other in-game verification command.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"instance":  {Type: "string", Description: "Target instance id."},
					"command":   {Type: "string", Description: "Console command, with or without a leading slash."},
					"transport": {Type: "string", Description: "Console transport.", Enum: []string{"auto", "stdin", "rcon", "msmp"}},
					"timeout":   {Type: "string", Description: "Command timeout, for example 5s; empty uses the core default."},
				},
				Required:             []string{"instance", "command"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolLogs,
			Description: "Return the ranked Top-N diagnostics of an instance log instead of the raw log: " +
				"each finding carries its kind, severity, file and line, plus the path of the raw log so " +
				"raw lines are read only when they are really needed. The tail parameter opts into raw lines.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"instance": {Type: "string", Description: "Target instance id."},
					"since":    {Type: "string", Description: "Keep only lines newer than a duration (5m) or a timestamp."},
					"limit":    {Type: "integer", Description: "Cap the returned diagnostics; zero uses the parser default.", Minimum: &minZero},
					"tail":     {Type: "integer", Description: "Also return the last N raw lines.", Minimum: &minZero},
				},
				Required:             []string{"instance"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolReset,
			Description: "Restore the clean world snapshot of an instance and start it again. The response " +
				"reports how long the snapshot restore itself took, so a caller can assert the reset stayed fast.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"instance": {Type: "string", Description: "Target instance id."},
				},
				Required:             []string{"instance"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolDiff,
			Description: "Diff an oracle instance against a target instance on a declarative parity scenario. " +
				"Both BloodCraft clients replay the scenario at the same time, the block state, entity positions, " +
				"pullbacks and packet streams are compared, and the response carries the ranked Top-N differences " +
				"plus the path of the complete JSON report.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"oracle":        {Type: "string", Description: "Instance id of the reference server."},
					"target":        {Type: "string", Description: "Instance id of the server under test."},
					"scenario":      {Type: "string", Description: "Scenario file path, builtin:<name> or builtin name."},
					"allBuiltins":   {Type: "boolean", Description: "Run every builtin parity scenario instead of one."},
					"top":           {Type: "integer", Description: "Cap the returned differences; zero uses the default of 10.", Minimum: &minZero},
					"out":           {Type: "string", Description: "Directory that receives the traces and the report."},
					"bloodcraftBin": {Type: "string", Description: "BloodCraft CLI to drive; empty uses BLOODCRAFT_BIN or bloodcraft on PATH."},
				},
				Required:             []string{"oracle", "target"},
				AdditionalProperties: false,
			},
		},
		{
			Name: ToolBench,
			Description: "Run the multi-bot load benchmark of one instance through the code daemon. " +
				"The daemon expects an exclusive benchmark lock, so the run is refused while another instance " +
				"of the container competes for the same CPU and RAM, and allowShared is reported as not a valid baseline. " +
				"BloodCraft bots drive the load while memory and MSPT are sampled. " +
				"Returns the compact MSPT percentiles, the memory trend, the Top-N Spark or JFR hotspots, " +
				"the Folia cross-thread exceptions and the path of the complete JSON report.",
			InputSchema: inputSchema{
				Type: "object",
				Properties: map[string]schemaProperty{
					"instance":      {Type: "string", Description: "Instance id to benchmark; it must be running."},
					"bots":          {Type: "integer", Description: "Number of BloodCraft bots that drive the load; zero uses the default of 10.", Minimum: &minZero},
					"scenario":      {Type: "string", Description: "Load scenario name or file; empty uses idle-load."},
					"duration":      {Type: "string", Description: "How long the load lasts, for example 30s or 2m; empty uses 30s."},
					"profiler":      {Type: "string", Description: "Profiler to collect: auto, spark, jfr or none.", Enum: []string{"auto", "spark", "jfr", "none"}},
					"allowShared":   {Type: "boolean", Description: "Run next to other instances; the result is never a valid MSPT baseline."},
					"top":           {Type: "integer", Description: "Cap the returned hotspots and exceptions; zero uses the default of 10.", Minimum: &minZero},
					"out":           {Type: "string", Description: "Directory that receives the complete report and the bot metrics."},
					"bloodcraftBin": {Type: "string", Description: "BloodCraft CLI to drive; empty uses BLOODCRAFT_BIN or bloodcraft on PATH."},
				},
				Required:             []string{"instance"},
				AdditionalProperties: false,
			},
		},
	}
}

// callTool validates the arguments of one tool and runs the shared operation.
func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	switch name {
	case ToolStart:
		var in struct {
			ID       string   `json:"id"`
			Core     string   `json:"core"`
			Version  string   `json:"version"`
			Build    string   `json:"build"`
			Port     int      `json:"port"`
			MemoryMB int      `json:"memoryMb"`
			CPUs     int      `json:"cpus"`
			Seed     string   `json:"seed"`
			Pack     string   `json:"pack"`
			Plugins  []string `json:"plugins"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Core) == "" {
			return nil, paramErrorf("core is required")
		}
		return s.ops.Start(ctx, cli.StartParams{
			ID:       in.ID,
			Core:     in.Core,
			Version:  in.Version,
			Build:    in.Build,
			Port:     in.Port,
			MemoryMB: in.MemoryMB,
			CPUs:     in.CPUs,
			Seed:     in.Seed,
			Pack:     in.Pack,
			Plugins:  in.Plugins,
		})

	case ToolList:
		var in struct{}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		return s.ops.List(ctx)

	case ToolDeploy:
		var in struct {
			Instance string `json:"instance"`
			File     string `json:"file"`
			Filename string `json:"filename"`
			Kind     string `json:"kind"`
			Strategy string `json:"strategy"`
			Command  string `json:"command"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Instance) == "" {
			return nil, paramErrorf("instance is required")
		}
		if strings.TrimSpace(in.File) == "" {
			return nil, paramErrorf("file is required")
		}
		return s.ops.Deploy(ctx, cli.DeployParams{
			Instance: in.Instance,
			File:     in.File,
			Filename: in.Filename,
			Kind:     in.Kind,
			Strategy: in.Strategy,
			Command:  in.Command,
		})

	case ToolExec:
		var in struct {
			Instance  string `json:"instance"`
			Command   string `json:"command"`
			Transport string `json:"transport"`
			Timeout   string `json:"timeout"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Instance) == "" {
			return nil, paramErrorf("instance is required")
		}
		if strings.TrimSpace(in.Command) == "" {
			return nil, paramErrorf("command is required")
		}
		return s.ops.Exec(ctx, cli.ExecParams{
			Instance:  in.Instance,
			Command:   in.Command,
			Transport: in.Transport,
			Timeout:   in.Timeout,
		})

	case ToolLogs:
		var in struct {
			Instance string `json:"instance"`
			Since    string `json:"since"`
			Limit    int    `json:"limit"`
			Tail     int    `json:"tail"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Instance) == "" {
			return nil, paramErrorf("instance is required")
		}
		return s.ops.Logs(ctx, cli.LogsParams{
			Instance: in.Instance,
			Since:    in.Since,
			Limit:    in.Limit,
			Tail:     in.Tail,
		})

	case ToolReset:
		var in struct {
			Instance string `json:"instance"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Instance) == "" {
			return nil, paramErrorf("instance is required")
		}
		return s.ops.Reset(ctx, cli.ResetParams{Instance: in.Instance})

	case ToolDiff:
		var in struct {
			Oracle        string `json:"oracle"`
			Target        string `json:"target"`
			Scenario      string `json:"scenario"`
			AllBuiltins   bool   `json:"allBuiltins"`
			Top           int    `json:"top"`
			Out           string `json:"out"`
			BloodCraftBin string `json:"bloodcraftBin"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Oracle) == "" {
			return nil, paramErrorf("oracle is required")
		}
		if strings.TrimSpace(in.Target) == "" {
			return nil, paramErrorf("target is required")
		}
		return s.ops.Diff(ctx, cli.DiffParams{
			Oracle:        in.Oracle,
			Target:        in.Target,
			Scenario:      in.Scenario,
			AllBuiltins:   in.AllBuiltins,
			Top:           in.Top,
			Out:           in.Out,
			BloodCraftBin: in.BloodCraftBin,
		})

	case ToolBench:
		var in struct {
			Instance      string `json:"instance"`
			Bots          int    `json:"bots"`
			Scenario      string `json:"scenario"`
			Duration      string `json:"duration"`
			Profiler      string `json:"profiler"`
			AllowShared   bool   `json:"allowShared"`
			Top           int    `json:"top"`
			Out           string `json:"out"`
			BloodCraftBin string `json:"bloodcraftBin"`
		}
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Instance) == "" {
			return nil, paramErrorf("instance is required")
		}
		return s.ops.Bench(ctx, cli.BenchParams{
			Instance:      in.Instance,
			Bots:          in.Bots,
			Scenario:      in.Scenario,
			Duration:      in.Duration,
			Profiler:      in.Profiler,
			AllowShared:   in.AllowShared,
			Top:           in.Top,
			Out:           in.Out,
			BloodCraftBin: in.BloodCraftBin,
		})

	default:
		return nil, paramErrorf("unknown tool %q", name)
	}
}

// decodeArgs decodes tool arguments strictly, so a misspelled field is
// reported instead of silently ignored.
func decodeArgs(raw json.RawMessage, out any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return paramErrorf("invalid arguments: %v", err)
	}
	return nil
}
