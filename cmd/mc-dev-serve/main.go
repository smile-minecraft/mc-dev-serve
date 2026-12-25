package main

import (
	"fmt"
	"io"
	"os"
)

const version = "0.0.1-dev"

func run(args []string, stdout io.Writer) int {
	if len(args) > 0 && (args[0] == "--version" || args[0] == "version") {
		fmt.Fprintf(stdout, "mc-dev-serve %s\n", version)
		return 0
	}

	fmt.Fprintln(stdout, "mc-dev-serve: All-in-one Docker sandbox, multi-server daemon, CLI, and MCP server for Minecraft development.")
	fmt.Fprintln(stdout, "Planned commands: start, list, deploy, exec, logs, reset, diff, bench, daemon, mcp, version")
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}
