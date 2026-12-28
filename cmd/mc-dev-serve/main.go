// Command mc-dev-serve is the single static binary of the sandbox. It runs the
// in-container daemon, the thin host-side CLI and the stdio MCP server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/mcp"
)

// version is a variable so release builds can inject the tag through
// -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// stdout and stderr stay separate: with --json the stdout must carry
	// nothing but the JSON document, so every diagnostic goes to stderr.
	os.Exit(runWithStreams(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run executes one invocation with the default stdio streams.
func run(args []string, stdout io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWithStreams(ctx, args, os.Stdin, stdout, stdout)
}

// runWithContext executes one invocation with an explicit context.
func runWithContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWithStreams(ctx, args, os.Stdin, stdout, stderr)
}

// runWithStreams wires the thin CLI and the stdio MCP server to one process.
func runWithStreams(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "mcp" {
		return runMCP(ctx, args[1:], stdin, stdout, stderr)
	}
	return cli.Run(ctx, args, cli.Options{
		Version: version,
		Stdin:   stdin,
		Stdout:  stdout,
		Stderr:  stderr,
	})
}

// runMCP serves the MCP stdio transport on the process streams.
func runMCP(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mc-dev-serve mcp: unexpected arguments: %v\n", fs.Args())
		return 2
	}

	cl, err := client.New(*daemonURL)
	if err != nil {
		fmt.Fprintf(stderr, "mc-dev-serve mcp: %v\n", err)
		return 1
	}
	srv, err := mcp.New(mcp.Options{
		Version: version,
		Ops:     cli.NewOps(cl),
		In:      stdin,
		Out:     stdout,
		Err:     stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mc-dev-serve mcp: %v\n", err)
		return 1
	}
	if err := srv.Serve(ctx); err != nil {
		// A closed stdin or an interrupt is a normal end of the session.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0
		}
		fmt.Fprintf(stderr, "mc-dev-serve mcp: %v\n", err)
		return 1
	}
	return 0
}
