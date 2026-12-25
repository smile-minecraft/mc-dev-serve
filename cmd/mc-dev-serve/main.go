package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/daemon"
)

const version = "0.0.1-dev"

const usageText = `mc-dev-serve: All-in-one Docker sandbox, multi-server daemon, CLI, and MCP server for Minecraft development.

Usage:
  mc-dev-serve <command> [flags]

Commands:
  daemon                  Run the in-container daemon HTTP server (:7777)
  health (status)         Query daemon /healthz
  mcp                     Start the stdio MCP server (not yet enabled)
  version, --version      Print version
  help, --help            Show this help

Planned commands: start, list, deploy, exec, logs, reset, diff, bench, daemon, mcp, version

Daemon flags:
  --addr                  Listen address (env MC_DEV_SERVE_ADDR, default :7777)
  --cache-dir             Shared cache directory (env MC_DEV_SERVE_CACHE_DIR, default /cache)
  --work-dir              Ephemeral work directory (env MC_DEV_SERVE_WORK_DIR, default /work)

Health flags:
  --daemon-url            Daemon base URL (env MC_DEV_SERVE_URL, default http://127.0.0.1:7777)
  --json                  Print the JSON health response
`

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func run(args []string, stdout io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWithContext(ctx, args, stdout, stdout)
}

func runWithContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, usageText)
		return 0
	}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "mc-dev-serve %s\n", version)
		return 0
	case "daemon":
		return runDaemon(ctx, args[1:], stdout, stderr)
	case "health", "status":
		return runHealth(ctx, args[1:], stdout, stderr)
	case "mcp":
		fmt.Fprintln(stdout, "mc-dev-serve mcp: stdio MCP transport is not enabled yet; it will expose the 6 dev tools in a later phase.")
		return 0
	default:
		fmt.Fprintf(stderr, "mc-dev-serve: unknown command %q\n\n", args[0])
		fmt.Fprint(stdout, usageText)
		return 2
	}
}

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", envOr("MC_DEV_SERVE_ADDR", daemon.DefaultAddr), "listen address")
	cacheDir := fs.String("cache-dir", envOr("MC_DEV_SERVE_CACHE_DIR", daemon.DefaultCacheDir), "shared cache directory")
	workDir := fs.String("work-dir", envOr("MC_DEV_SERVE_WORK_DIR", daemon.DefaultWorkDir), "ephemeral work directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mc-dev-serve daemon: unexpected arguments: %v\n", fs.Args())
		return 2
	}

	srv := daemon.New(daemon.Config{
		Addr:     *addr,
		CacheDir: *cacheDir,
		WorkDir:  *workDir,
		Version:  version,
	})
	fmt.Fprintf(stdout, "mc-dev-serve daemon listening on %s (cache=%s, work=%s)\n", *addr, *cacheDir, *workDir)
	if err := srv.Start(ctx); err != nil {
		fmt.Fprintf(stderr, "mc-dev-serve daemon: %v\n", err)
		return 1
	}
	return 0
}

func runHealth(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mc-dev-serve health: unexpected arguments: %v\n", fs.Args())
		return 2
	}

	c, err := client.New(*daemonURL)
	if err != nil {
		fmt.Fprintf(stderr, "mc-dev-serve health: %v\n", err)
		return 1
	}
	health, err := c.Health(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "mc-dev-serve health: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(health); err != nil {
			fmt.Fprintf(stderr, "mc-dev-serve health: encode response: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "status: %s\nversion: %s\nuptime: %ds\n", health.Status, health.Version, health.UptimeSeconds)
		fmt.Fprintf(stdout, "cache (%s): exists=%t writable=%t isTmpfs=%t\n",
			health.Mounts.Cache.Path, health.Mounts.Cache.Exists, health.Mounts.Cache.Writable, health.Mounts.Cache.IsTmpfs)
		fmt.Fprintf(stdout, "work (%s): exists=%t writable=%t isTmpfs=%t\n",
			health.Mounts.Work.Path, health.Mounts.Work.Exists, health.Mounts.Work.Writable, health.Mounts.Work.IsTmpfs)
	}

	if health.Status != api.StatusOK || !health.Mounts.Cache.Writable || !health.Mounts.Work.Writable {
		fmt.Fprintln(stderr, "mc-dev-serve health: daemon is degraded")
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}
