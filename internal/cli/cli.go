package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/daemon"
)

// Options carries everything the CLI needs from the process entry point. The
// stdout and stderr writers stay separate, so an error message never pollutes
// the JSON a caller reads from stdout.
type Options struct {
	Version string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
}

func (o Options) withDefaults() Options {
	if o.Stdin == nil {
		o.Stdin = strings.NewReader("")
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	if o.Version == "" {
		o.Version = "0.0.1-dev"
	}
	return o
}

// Usage renders the help text of the binary.
func Usage(version string) string {
	return fmt.Sprintf(`mc-dev-serve %s: all-in-one sandbox, multi-server daemon, CLI and MCP server for Minecraft development.

Usage:
  mc-dev-serve <command> [flags]

Commands:
  start                   Start one isolated instance (--core paper|purpur|vanilla|pumpkin)
  list                    List the instances of the daemon
  deploy                  Upload a local artifact into a running instance
  exec                    Run one console command on an instance
  logs                    Print the ranked Top-N diagnostics of an instance log
  diff                    Diff two instances on a declarative parity scenario
  bench                   Run the exclusive multi-bot load benchmark with Spark or JFR
  reset                   Restore the clean world snapshot of an instance
  stop                    Gracefully stop an instance
  daemon                  Run the in-container daemon HTTP server (:7777)
  health (status)         Query daemon /healthz
  mcp                     Serve the MCP stdio server with the 8 dev tools
  version, --version      Print version
  help, --help            Show this help

Every command accepts --daemon-url (env MC_DEV_SERVE_URL) and --json. With
--json the stdout carries exactly the compact JSON the matching MCP tool
returns; errors always go to stderr.

Examples:
  mc-dev-serve start --core paper --memory 1024 --cpus 2 --plugin build/BloodCraft.jar
  mc-dev-serve start --core paper --pack build/pack/manifest.json
  mc-dev-serve list --json
  mc-dev-serve deploy paper-1 --file build/BloodCraft.jar --strategy reload
  mc-dev-serve deploy paper-1 --kind pack --file build/pack/manifest.json
  mc-dev-serve exec paper-1 -- "tick freeze"
  mc-dev-serve logs paper-1 --limit 3
  mc-dev-serve diff paper-1 pumpkin-1 --scenario movement-zero-pullback
  mc-dev-serve diff paper-1 pumpkin-1 --all-builtins --top 5 --out /tmp/diff
  mc-dev-serve bench paper-1 --bots 10 --scenario idle-load --duration 30s
  mc-dev-serve bench paper-1 --profiler jfr --allow-shared --top 5 --out /tmp/bench
  mc-dev-serve reset paper-1

Daemon flags:
  --addr                  Listen address (env MC_DEV_SERVE_ADDR, default :7777)
  --cache-dir             Shared cache directory (env MC_DEV_SERVE_CACHE_DIR, default /cache)
  --work-dir              Ephemeral work directory (env MC_DEV_SERVE_WORK_DIR, default /work)
`, version)
}

// Run dispatches one CLI invocation and returns the process exit code.
func Run(ctx context.Context, args []string, opts Options) int {
	opts = opts.withDefaults()
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(opts.Stdout, Usage(opts.Version))
		return 0
	}

	cmd := command{name: args[0], opts: opts}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(opts.Stdout, "mc-dev-serve %s\n", opts.Version)
		return 0
	case "daemon":
		return cmd.runDaemon(ctx, args[1:])
	case "health", "status":
		return cmd.runHealth(ctx, args[1:])
	case "start":
		return cmd.runStart(ctx, args[1:])
	case "list":
		return cmd.runList(ctx, args[1:])
	case "deploy":
		return cmd.runDeploy(ctx, args[1:])
	case "exec":
		return cmd.runExec(ctx, args[1:])
	case "logs":
		return cmd.runLogs(ctx, args[1:])
	case "diff":
		return cmd.runDiff(ctx, args[1:])
	case "bench":
		return cmd.runBench(ctx, args[1:])
	case "reset":
		return cmd.runReset(ctx, args[1:])
	case "stop":
		return cmd.runStop(ctx, args[1:])
	default:
		fmt.Fprintf(opts.Stderr, "mc-dev-serve: unknown command %q\n\n", args[0])
		fmt.Fprint(opts.Stderr, Usage(opts.Version))
		return 2
	}
}

// command carries the shared writers of one subcommand.
type command struct {
	name string
	opts Options
}

// fail reports a runtime failure on stderr and selects exit code 1.
func (c command) fail(err error) int {
	fmt.Fprintf(c.opts.Stderr, "mc-dev-serve %s: %v\n", c.name, err)
	return 1
}

// failf reports a formatted runtime failure on stderr.
func (c command) failf(format string, args ...any) int {
	fmt.Fprintf(c.opts.Stderr, "mc-dev-serve %s: %s\n", c.name, fmt.Sprintf(format, args...))
	return 1
}

// usage reports a usage error on stderr and selects exit code 2.
func (c command) usage(format string, args ...any) int {
	fmt.Fprintf(c.opts.Stderr, "mc-dev-serve %s: %s\n", c.name, fmt.Sprintf(format, args...))
	return 2
}

// newClient builds the daemon client of one subcommand.
func (c command) newClient(daemonURL string) (*client.Client, error) {
	return client.New(daemonURL)
}

// writeJSON encodes one compact JSON document on stdout.
func (c command) writeJSON(v any) int {
	enc := json.NewEncoder(c.opts.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return c.failf("encode response: %v", err)
	}
	return 0
}

// boolFlags are the flags of every subcommand that carry no value.
var boolFlags = map[string]bool{"json": true, "all-builtins": true, "allow-shared": true}

// splitArgs separates flags from positional arguments, so a caller may write
// "deploy paper-1 --file build.jar" instead of being forced to put every flag
// before the instance id. The standard flag package stops at the first
// positional argument, so the two sets are split here before parsing.
func splitArgs(args []string) (flags, positional []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			return flags, positional
		}
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			name := strings.TrimLeft(arg, "-")
			if strings.Contains(name, "=") || boolFlags[name] {
				continue
			}
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, arg)
	}
	return flags, positional
}

// pluginFlag collects the repeatable --plugin flag.
type pluginFlag []string

func (p *pluginFlag) String() string { return strings.Join(*p, ",") }

func (p *pluginFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("plugin path must not be empty")
	}
	*p = append(*p, trimmed)
	return nil
}

func (c command) runStart(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	core := fs.String("core", "", "server core: paper, purpur, vanilla or pumpkin")
	version := fs.String("version", "", "core version")
	build := fs.String("build", "", "core build")
	id := fs.String("id", "", "instance id (derived from the core when empty)")
	port := fs.Int("port", 0, "server port (allocated when zero)")
	memory := fs.Int("memory", 0, "memory quota in MB")
	cpus := fs.Int("cpus", 0, "cpu quota")
	seed := fs.String("seed", "", "world seed")
	pack := fs.String("pack", "", "resource pack manifest.json or .zip the daemon hosts for this instance")
	var plugins pluginFlag
	fs.Var(&plugins, "plugin", "local plugin file deployed after start (repeatable)")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Start(ctx, StartParams{
		ID:       *id,
		Core:     *core,
		Version:  *version,
		Build:    *build,
		Port:     *port,
		MemoryMB: *memory,
		CPUs:     *cpus,
		Seed:     *seed,
		Pack:     *pack,
		Plugins:  plugins,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderStart(c.opts.Stdout, result)
	return 0
}

func (c command) runList(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).List(ctx)
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderList(c.opts.Stdout, result)
	return 0
}

func (c command) runDeploy(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	instance := fs.String("instance", "", "target instance id")
	file := fs.String("file", "", "local artifact to upload")
	artifact := fs.String("artifact", "", "alias of --file")
	kind := fs.String("kind", api.DeployKindPlugin, "artifact kind: plugin, core or pack")
	strategy := fs.String("strategy", api.DeployStrategyReload, "deploy strategy: reload or restart")
	reloadCommand := fs.String("reload-command", "", "console command sent for the reload strategy")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if *instance == "" && len(positional) > 0 {
		*instance = positional[0]
		positional = positional[1:]
	}
	if *file == "" && len(positional) > 0 {
		*file = positional[0]
		positional = positional[1:]
	}
	if *file == "" && *artifact != "" {
		*file = *artifact
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Deploy(ctx, DeployParams{
		Instance: *instance,
		File:     *file,
		Kind:     *kind,
		Strategy: *strategy,
		Command:  *reloadCommand,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderDeploy(c.opts.Stdout, result)
	return 0
}

func (c command) runExec(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	instance := fs.String("instance", "", "target instance id")
	transport := fs.String("transport", api.TransportAuto, "console transport: auto, stdin, rcon or msmp")
	timeout := fs.String("timeout", "", "command timeout, for example 5s")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if *instance == "" && len(positional) > 0 {
		*instance = positional[0]
		positional = positional[1:]
	}
	commandText := strings.TrimSpace(strings.Join(positional, " "))

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Exec(ctx, ExecParams{
		Instance:  *instance,
		Command:   commandText,
		Transport: *transport,
		Timeout:   *timeout,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderExec(c.opts.Stdout, result)
	return 0
}

func (c command) runLogs(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	instance := fs.String("instance", "", "target instance id")
	since := fs.String("since", "", "keep only lines newer than a duration (5m) or timestamp")
	limit := fs.Int("limit", 0, "cap the returned diagnostics")
	tail := fs.Int("tail", 0, "also return the last N raw lines")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if *instance == "" && len(positional) > 0 {
		*instance = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Logs(ctx, LogsParams{
		Instance: *instance,
		Since:    *since,
		Limit:    *limit,
		Tail:     *tail,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderLogs(c.opts.Stdout, result)
	return 0
}

func (c command) runReset(ctx context.Context, args []string) int {
	return c.runInstanceAction(ctx, "reset", args)
}

func (c command) runStop(ctx context.Context, args []string) int {
	return c.runInstanceAction(ctx, "stop", args)
}

// runInstanceAction serves the single-instance commands that only take an id.
func (c command) runInstanceAction(ctx context.Context, action string, args []string) int {
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	instance := fs.String("instance", "", "target instance id")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if *instance == "" && len(positional) > 0 {
		*instance = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	ops := NewOps(cl)
	if action == "reset" {
		result, err := ops.Reset(ctx, ResetParams{Instance: *instance})
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return c.writeJSON(result)
		}
		renderReset(c.opts.Stdout, result)
		return 0
	}
	result, err := ops.Stop(ctx, StopParams{Instance: *instance})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderStop(c.opts.Stdout, result)
	return 0
}

func (c command) runHealth(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the JSON health response")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	health, err := cl.Health(ctx)
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		if code := c.writeJSON(health); code != 0 {
			return code
		}
	} else {
		renderHealth(c.opts.Stdout, health)
	}
	if health.Status != api.StatusOK {
		return c.failf("daemon reports status %s", health.Status)
	}
	return 0
}

func (c command) runDaemon(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	addr := fs.String("addr", envOr("MC_DEV_SERVE_ADDR", daemon.DefaultAddr), "listen address")
	cacheDir := fs.String("cache-dir", envOr("MC_DEV_SERVE_CACHE_DIR", daemon.DefaultCacheDir), "shared cache directory")
	workDir := fs.String("work-dir", envOr("MC_DEV_SERVE_WORK_DIR", daemon.DefaultWorkDir), "ephemeral work directory")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	srv := daemon.New(daemon.Config{
		Addr:     *addr,
		CacheDir: *cacheDir,
		WorkDir:  *workDir,
		Version:  c.opts.Version,
	})
	fmt.Fprintf(c.opts.Stdout, "mc-dev-serve daemon listening on %s (cache=%s, work=%s)\n", *addr, *cacheDir, *workDir)
	if err := srv.Start(ctx); err != nil {
		return c.fail(err)
	}
	return 0
}

// envOr returns the environment value or a fallback.
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
