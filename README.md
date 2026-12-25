English | [繁體中文](./README.zh-TW.md)

# mc-dev-serve

**All-in-one Docker sandbox, multi-server daemon, CLI, and MCP server for automated Minecraft server & plugin development, dual-server parity diffing, and load benchmarking.**

`mc-dev-serve` is the core test control plane of the `smile-minecraft` 4-repo AI-agent automation toolchain—working alongside [mc-spec](https://github.com/smile-minecraft/mc-spec), [mc-asset](https://github.com/smile-minecraft/mc-asset), and [BloodCraft](https://github.com/smile-minecraft/BloodCraft).

> **Project Status**: Early scaffold (`v0.0.1-dev`). Core architecture and phased implementation plans are active; CLI/MCP commands and Docker image are being built incrementally.

## Architecture Highlights

- **Single Multi-Arch Container, Zero Pre-Baked Cores**: Maintains one lightweight `linux/amd64` + `linux/arm64` Docker image containing a minimal Linux base, slim JRE 21, and the `mc-dev-serve` Go daemon. No Minecraft server jars are baked into the image.
- **On-Demand Downloads & Shared Cache (`/cache`)**: Automatically fetches official server builds from Mojang Piston Meta (Vanilla), PaperMC Fill API (Paper, Folia, Velocity), Purpur API, and GitHub Releases (arch-aware PumpkinMC binaries), plus additional Temurin JRE versions from Adoptium API. Instances reuse cached artifacts via hardlinks/symlinks.
- **Multi-Instance Isolation on `tmpfs`**: Runs multiple server cores simultaneously inside one container (e.g., Paper on `25565`, Folia on `25566`, PumpkinMC on `25567`) under `/work/<instance_id>/` mounted on `--tmpfs`, avoiding macOS bind-mount chunk I/O bottlenecks and enabling sub-0.5s clean world resets.
- **Single Static Go Binary (`CGO_ENABLED=0`)**: One compiled binary serves as the host Thin CLI, stdio MCP server (`mc-dev-serve mcp`), and in-container process manager daemon (`:7777`).
- **Unified Control, Build/Log Diagnostics & Resource Pack Hosting**: Adapts `stdin`, `RCON`, and PumpkinMC MSMP WebSocket with deterministic test primitives (`/tick freeze`, `/tick step`, `/op`, `/tp`); parses Gradle/Maven/Cargo build errors and server stacktraces/panics/watchdogs into compact structured summaries; hosts `mc-asset` resource packs with automatic SHA-1 injection into `server.properties`.
- **Same-Container Dual-Server Diff & Load Benchmarking**: Orchestrates `BloodCraft` against an Oracle and Target server side by side (`diff`) or launches multi-bot load tests with Spark/JVM JFR profiling (`bench`).

## Planned Container Startup

```bash
docker run -d --name mc-dev-serve \
  -p 7777:7777 \
  -p 25565-25585:25565-25585 \
  -v mc-cache:/cache \
  --tmpfs /work \
  smile-minecraft/mc-dev-serve
```

## Planned CLI & MCP Surface

Every CLI command supports human-readable output and `--json`, sharing the same underlying logic with `mc-dev-serve mcp` (stdio):

| CLI Command | MCP Tool | Description |
| --- | --- | --- |
| `mc-dev-serve start` | `dev_serve_start` | Fetch core & JRE on demand, allocate port, start server instance (`--core`, `--version`, `--plugin`, `--world`, `--pack`) |
| `mc-dev-serve list` | `dev_serve_list` | List active instances with core type, version, port, CPU/RAM usage, and status |
| `mc-dev-serve deploy` | `dev_serve_deploy` | Upload and deploy compiled plugin/core artifact with hot-reload or fast restart |
| `mc-dev-serve exec` | `dev_serve_exec` | Execute server commands over stdin/RCON/MSMP with timeout control |
| `mc-dev-serve logs` | `dev_serve_logs` | Return structured filtered compile errors, Java stacktraces, Rust panics, and watchdog reports |
| `mc-dev-serve reset` | `dev_serve_reset` | Reset world and plugin state inside `tmpfs` to a clean snapshot in < 0.5s |
| `mc-dev-serve diff` | `dev_serve_diff` | Run declarative dual-server parity scenarios via BloodCraft and return structured diffs |
| `mc-dev-serve bench` | `dev_serve_bench` | Run exclusive multi-bot load benchmarks reporting MSPT (P50/P95/P99), memory, and hotspots |

## Ecosystem

- **[mc-spec](https://github.com/smile-minecraft/mc-spec)**: Offline sub-10ms read-only Minecraft knowledge engine (Go + SQLite FTS5).
- **[mc-asset](https://github.com/smile-minecraft/mc-asset)**: Deterministic Minecraft pixel-art, 3D model, animation, and resource-pack toolchain with typed codegen and SHA-1 manifests.
- **[BloodCraft](https://github.com/smile-minecraft/BloodCraft)**: Zero-GC headless Minecraft bot engine (CLI, C-ABI, Python SDK, MCP) for live-server verification, packet tracing, and load testing.

## Development

```bash
go test -race ./...
go build ./cmd/mc-dev-serve
```

## License

[MIT](./LICENSE)
