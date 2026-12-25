English | [繁體中文](./README.zh-TW.md)

# mc-dev-serve

**All-in-one Docker sandbox, multi-server daemon, CLI, and MCP server for automated Minecraft server & plugin development, dual-server parity diffing, and load benchmarking.**

`mc-dev-serve` is the core test control plane of the `smile-minecraft` 4-repo AI-agent automation toolchain—working alongside [mc-spec](https://github.com/smile-minecraft/mc-spec), [mc-asset](https://github.com/smile-minecraft/mc-asset), and [BloodCraft](https://github.com/smile-minecraft/BloodCraft).

> **Project Status**: All three phases are implemented—isolated multi-instance lifecycle, same-container dual-server parity diffing, exclusive load benchmarking with Spark/JFR profiling, and resource pack hosting. `go test -race ./...` covers every surface end to end.

## Architecture Highlights

- **Single Multi-Arch Container, Zero Pre-Baked Cores**: One lightweight `linux/amd64` + `linux/arm64` Docker image containing a minimal Linux base, a slim Temurin 21 JRE, and the `mc-dev-serve` Go daemon. No Minecraft server jars are baked into the image.
- **On-Demand Downloads & Shared Cache (`/cache`)**: Fetches official server builds from Mojang Piston Meta (Vanilla), the PaperMC Fill API (Paper, Folia, Velocity), the Purpur API, and GitHub Releases (arch-aware PumpkinMC binaries), plus additional Temurin JRE versions from the Adoptium API. Instances reuse cached artifacts through hardlinks.
- **Multi-Instance Isolation on `tmpfs`**: Runs several cores simultaneously inside one container under `/work/<instance_id>/`, mounted on `--tmpfs`. Every instance gets its own dynamically allocated game port (25565-25585) and RCON port (25575-25595) from one shared allocator, its own enforced memory/CPU quota, and its own deterministic test world (fixed seed, mob spawning and weather cycle off).
- **Single Static Go Binary (`CGO_ENABLED=0`)**: One binary is the host Thin CLI, the stdio MCP server (`mc-dev-serve mcp`), and the in-container daemon (`daemon`, `:7777`). The CLI and the MCP server call the same operation layer, so `--json` output and MCP tool results cannot drift apart.
- **Fast Snapshot Reset**: The clean world is snapshotted on first start; `reset` restores it in place in under 0.5 s and restarts the instance on its original ports.
- **Unified Console & Structured Diagnostics**: Adapts `stdin`, RCON and PumpkinMC MSMP WebSocket, and offers deterministic test primitives (`/tick freeze`, `/tick step`). `logs` returns ranked Top-N diagnostics instead of the raw log: `gradle-compile`, `maven-compile`, `cargo-compile`, `java-stacktrace`, `rust-panic` and `watchdog`, each with file, line and occurrence count.
- **Resource Pack Hosting**: `--pack` accepts an `mc-asset` `manifest.json` or a bare `.zip`. The daemon verifies the SHA-1, hosts the pack at `/packs/<instance-id>/<sha1>.zip`, and writes `resource-pack` and `resource-pack-sha1` into `server.properties`.
- **Same-Container Dual-Server Diff & Load Benchmarking**: `diff` drives BloodCraft against an oracle and a target server concurrently and reports ranked Top-N differences; `bench` runs an exclusive multi-bot load test with Spark/JFR profiling.

## Container Startup

```bash
docker buildx build --platform linux/amd64,linux/arm64 -t smile-minecraft/mc-dev-serve .

docker run -d --name mc-dev-serve \
  -p 7777:7777 \
  -p 25565-25585:25565-25585 \
  -v mc-cache:/cache \
  --tmpfs /work \
  smile-minecraft/mc-dev-serve
```

The image entrypoint is the daemon itself:
`mc-dev-serve daemon --addr :7777 --cache-dir /cache --work-dir /work`.
It ships a `HEALTHCHECK` that calls `mc-dev-serve health --daemon-url http://127.0.0.1:7777`.

## CLI Reference

Every command accepts `--daemon-url` (env `MC_DEV_SERVE_URL`) and `--json`. With
`--json` stdout carries exactly the structured document the matching MCP tool
returns; errors always go to stderr.

| CLI Command | MCP Tool | Description |
| --- | --- | --- |
| `mc-dev-serve start` | `dev_serve_start` | Fetch core & JRE on demand, allocate ports, start an isolated instance (`--core`, `--version`, `--build`, `--id`, `--port`, `--memory`, `--cpus`, `--seed`, `--pack`, repeatable `--plugin`) |
| `mc-dev-serve list` | `dev_serve_list` | List instances with core, state, ports, directory, quota and hosted resource pack |
| `mc-dev-serve deploy` | `dev_serve_deploy` | Upload and install an artifact (`--file`, `--kind plugin\|core\|pack`, `--strategy reload\|restart`, `--reload-command`) |
| `mc-dev-serve exec` | `dev_serve_exec` | Run one console command (`--transport auto\|stdin\|rcon\|msmp`, `--timeout 10s`) |
| `mc-dev-serve logs` | `dev_serve_logs` | Ranked Top-N diagnostics of the instance log (`--since`, `--limit`, `--tail`) |
| `mc-dev-serve reset` | `dev_serve_reset` | Restore the clean world snapshot in < 0.5 s and restart the instance |
| `mc-dev-serve diff` | `dev_serve_diff` | Diff an oracle against a target on a parity scenario (`--oracle`, `--target`, `--scenario`, `--all-builtins`, `--top`, `--out`, `--bloodcraft-bin`) |
| `mc-dev-serve bench` | `dev_serve_bench` | Exclusive multi-bot load benchmark (`--bots`, `--scenario`, `--duration`, `--profiler auto\|spark\|jfr\|none`, `--allow-shared`, `--top`, `--out`, `--bloodcraft-bin`) |
| `mc-dev-serve stop` | — | Gracefully stop one instance |
| `mc-dev-serve daemon` | — | Run the in-container daemon (`--addr`, `--cache-dir`, `--work-dir`) |
| `mc-dev-serve health` / `status` | — | Query `/healthz` |
| `mc-dev-serve mcp` | — | Serve the MCP stdio server with the 8 `dev_serve_*` tools |
| `mc-dev-serve version` / `help` | — | Print the version or the usage text |

Examples:

```bash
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
```

Supported cores: `vanilla`, `paper`, `folia`, `velocity`, `purpur`, `pumpkin`.

## MCP Tools

`mc-dev-serve mcp` speaks MCP over stdio and exposes eight tools. Every tool
returns the same structured content as its CLI counterpart with `--json`.

| Tool | Arguments | Returns |
| --- | --- | --- |
| `dev_serve_start` | `core`, `id`, `version`, `build`, `port`, `memoryMb`, `cpus`, `seed`, `pack`, `plugins` | Instance summary plus the deployed plugins |
| `dev_serve_list` | — | Every instance with state, ports and resource pack |
| `dev_serve_deploy` | `instance`, `file`, `filename`, `kind`, `strategy`, `command` | Deploy summary (path, bytes, SHA-256/SHA-1, reloaded/restarted) |
| `dev_serve_exec` | `instance`, `command`, `transport`, `timeout` | Captured output, transport and duration |
| `dev_serve_logs` | `instance`, `since`, `limit`, `tail` | Ranked diagnostics, counts, noise lines and the raw log path |
| `dev_serve_reset` | `instance` | Restore duration, restore timestamp and instance state |
| `dev_serve_diff` | `oracle`, `target`, `scenario`, `allBuiltins`, `top`, `out`, `bloodcraftBin` | Verdict, counts, Top-N differences, metrics and report/trace paths |
| `dev_serve_bench` | `instance`, `bots`, `scenario`, `duration`, `profiler`, `allowShared`, `top`, `out`, `bloodcraftBin` | MSPT percentiles, memory trend, Top-N hotspots, Folia exceptions and the report path |

## Environment Variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `MC_DEV_SERVE_URL` | — | Daemon base URL used by every CLI command |
| `MC_DEV_SERVE_ADDR` | `:7777` | Daemon listen address |
| `MC_DEV_SERVE_CACHE_DIR` | `/cache` | Shared artifact cache directory |
| `MC_DEV_SERVE_WORK_DIR` | `/work` | Ephemeral instance work directory |
| `BLOODCRAFT_BIN` | `bloodcraft` | BloodCraft CLI driven by `diff` and `bench` |

## Builtin Vanilla Parity Scenarios

`diff` ships five declarative scenarios, all written in the same scenario
language the CLI accepts, so a builtin can never drift from a custom file:

| Scenario | What it compares |
| --- | --- |
| `movement-zero-pullback` | Player movement, position and server pullbacks |
| `block-place-break` | Block placement and breaking state |
| `redstone-piston-pulse` | Redstone power and piston extend/retract |
| `fluid-water-flow` | Water source placement and flow reach |
| `inventory-container-sync` | Inventory clicks and container contents |

`--scenario` also accepts `builtin:<name>` or a path to a custom YAML/JSON
scenario file. The report carries `verdict` (`pass`/`fail`), per-category
`counts` (`blocks`, `entities`, `pullbacks`, `packets`, `conditions`),
`topDiffs`, `metrics`, and the paths of the complete report and both packet
traces. `--out` keeps those files.

## Resource Pack Hosting

`start --pack` and `deploy --kind pack` accept an `mc-asset` `manifest.json` or a
bare `.zip`:

```json
{
  "name": "BloodCraft Pack",
  "version": "1.0.0",
  "format": "zip",
  "zip": "mc-asset-1.0.0.zip",
  "sha1": "<40 hex characters of the archive>",
  "size": 12345
}
```

The daemon verifies the SHA-1, serves the archive at
`GET /packs/<instance-id>/<sha1>.zip` (with `ETag`, `Content-Type: application/zip`
and `HEAD` support) and writes `resource-pack` and `resource-pack-sha1` into the
instance `server.properties`. A tampered archive is rejected with
`ErrSHA1Mismatch`; deleting the instance stops hosting its pack immediately.

## Exclusive Load Benchmark

`bench` refuses to run while another instance of the container is active, and a
second concurrent benchmark is rejected by the daemon lock. `--allow-shared`
runs next to other instances and reports `benchmarkValid: false`: it is a smoke
run, never a baseline. The result carries MSPT P50/P95/P99, the memory trend,
Top-N Spark or JFR hotspots (`--profiler auto|spark|jfr|none`), the Folia
cross-thread exceptions, and the path of the complete JSON report.

## Parallel Worktrees in One Container

One daemon serves several `git worktree` checkouts at once.
`tests/phase3_worktree_parallel_test.go` starts three worktrees (`wt-1`,
`wt-2`, `wt-3`) on different cores concurrently and asserts that they get
disjoint game and RCON ports, isolated directories and worlds, their own
resource pack URL and `server.properties` keys, and their own plugin jar—and
that a `reset` of `wt-1` leaves `wt-2` and `wt-3` running, untouched, on the
same ports and PIDs.

## Agent Skills

Two standard Agent Skills under `skills/` capture the end-to-end workflows,
each ending with a mandatory human verification and AI disclosure gate:

- [`skills/plugin-dev-pipeline/SKILL.md`](./skills/plugin-dev-pipeline/SKILL.md):
  mc-spec → git worktree → mc-asset → `start --pack` → build/deploy/verify/logs/reset →
  exclusive `bench` → release gate (Modrinth / Hangar / SpigotMC).
- [`skills/core-parity-fix-pipeline/SKILL.md`](./skills/core-parity-fix-pipeline/SKILL.md):
  mc-spec → git worktree → oracle/target pair → `diff` with the builtin scenarios →
  fix and re-verify to `verdict: "pass"` → upstream PR gate.

## Ecosystem

- **[mc-spec](https://github.com/smile-minecraft/mc-spec)**: Offline sub-10ms read-only Minecraft knowledge engine (Go + SQLite FTS5).
- **[mc-asset](https://github.com/smile-minecraft/mc-asset)**: Deterministic Minecraft pixel-art, 3D model, animation, and resource-pack toolchain with typed codegen and SHA-1 manifests.
- **[BloodCraft](https://github.com/smile-minecraft/BloodCraft)**: Zero-GC headless Minecraft bot engine (CLI, C-ABI, Python SDK, MCP) for live-server verification, packet tracing, and load testing.

## Development

```bash
gofmt -l .
go vet ./...
go test -race ./...
go build ./...
```

`scripts/verify.sh` runs exactly these four steps; CI runs the same checks plus a
cross-build matrix (`darwin/arm64`, `linux/amd64`, `linux/arm64`, `windows/amd64`
with `CGO_ENABLED=0`).

## License

[MIT](./LICENSE)
