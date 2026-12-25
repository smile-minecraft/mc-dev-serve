---
name: plugin-dev-pipeline
description: Fully automated Minecraft plugin development pipeline. Chains mc-spec, git worktree, mc-asset, mc-dev-serve (start, deploy, exec, logs, reset, bench) and BloodCraft inside one container to implement, deploy, verify and benchmark a plugin, and ends with a mandatory human verification and AI disclosure gate before any public release. Use when building or fixing a plugin, when validating it on a live server, or when preparing a Modrinth, Hangar or SpigotMC release.
---

# Plugin Automated Development Pipeline

This skill is the standard end-to-end workflow for changing a plugin (for
example BloodCraft) with AI agents. Every step is observable: it produces a
JSON document, a file or a server log, never a guess.

The pipeline runs inside the single `mc-dev-serve` container. One daemon can
serve several `git worktree` checkouts at once, each with its own ports, world
and resource pack, so parallel agents never collide.

## When to use this skill

- Implementing a new plugin feature or fixing a plugin bug.
- Reproducing a plugin problem on a live server and confirming the fix.
- Regenerating resource pack assets and verifying the pack a server hands out.
- Producing a benchmark baseline before a release.
- Preparing a public release on Modrinth, Hangar or SpigotMC.

## Preconditions

- Daemon reachable: `mc-dev-serve health --json` (or `MC_DEV_SERVE_URL`).
- Toolchain on PATH: `mc-spec`, `mc-asset`, `bloodcraft` (or `BLOODCRAFT_BIN`),
  the plugin build tool (`./gradlew`), `git` and `mc-dev-serve`.
- Never run two pipelines in the same worktree; create one worktree per task.

## Step 1 — Query the target API with mc-spec (two-stage)

Query in two stages so the context stays small: an index search returns short
hits, and only the hit you need is read in full.

```bash
# Stage 1: index search. Cheap: ids, titles and short snippets only.
mc-spec search "BlockPlaceEvent" --version 1.21.4

# Stage 2: read exactly one hit in full.
mc-spec show <hit-id>
```

Rules:

- Search first, read second. Never dump a whole API page into the context.
- Record the version you queried: it must equal the `--version` the instance
  runs, otherwise the API may not exist on that server.
- Confirm the event, packet or command exists on **both** the plugin API and the
  server core you will test on.
- Use `mc-spec --help` for the exact flags of the installed version.

## Step 2 — Create an isolated git worktree

```bash
git worktree add -b feat/<topic> ../wt-<topic> origin/main
cd ../wt-<topic>
```

Rules:

- Never edit on `main` or `master`.
- One worktree per task. The worktree path is what you pass to the instance id
  below, so the instance, the branch and the build output stay recognisable.
- Keep internal notes in `.project-doc/` (git-ignored); never commit them.

## Step 3 — Generate assets with mc-asset

Generate textures, models, constants and the resource pack, then hand the
manifest to the daemon:

```bash
mc-asset --help                       # exact subcommands of the installed version
# output of the asset build:
#   build/pack/mc-asset-<version>.zip   the pack archive
#   build/pack/manifest.json            the manifest mc-dev-serve reads
```

`mc-dev-serve` accepts a manifest with this schema:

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

Rules:

- The `sha1` in the manifest must match the archive byte for byte. The daemon
  rejects a mismatch instead of hosting a broken pack.
- A bare `.zip` is also accepted; the daemon hashes it directly.
- The manifest is the contract. Do not hand-edit the archive after the manifest
  is written.

## Step 4 — Start one isolated instance

```bash
mc-dev-serve start --id wt-<topic> \
  --core paper --version 1.21.4 \
  --memory 1024 --cpus 2 --seed 1234 \
  --pack build/pack/manifest.json \
  --json
```

MCP equivalent: `dev_serve_start` with
`{"id":"wt-<topic>","core":"paper","version":"1.21.4","memoryMb":1024,"cpus":2,"pack":"build/pack/manifest.json"}`.

What the daemon does for you:

- Allocates a free game port and a free RCON port, so parallel instances in the
  same container never collide.
- Creates an isolated directory `/work/<instance-id>/` with a deterministic test
  world (fixed seed, mob spawning and weather cycle off).
- Hosts the resource pack at `/packs/<instance-id>/<sha1>.zip` and writes
  `resource-pack` and `resource-pack-sha1` into `server.properties`.
- Captures the clean world snapshot used by `reset`.

Supported cores: `vanilla`, `paper`, `folia`, `velocity`, `purpur`, `pumpkin`.

## Step 5 — Build, deploy, verify, diagnose, reset

```bash
# 5a. Build the plugin.
./gradlew build

# 5b. Deploy the artifact into the running instance.
mc-dev-serve deploy wt-<topic> --file build/libs/BloodCraft.jar \
  --kind plugin --strategy reload --json
#   --strategy reload   asks the running server to reload the artifact
#   --strategy restart  fast incremental restart, use when the plugin cannot reload
#   --kind plugin|core|pack

# 5c. Verify on the live server. Prefer BloodCraft over hand-rolled clients.
bloodcraft run --host 127.0.0.1 --port <server-port> --scenario <name>
# Deterministic primitives when a scenario needs a frozen tick loop:
mc-dev-serve exec wt-<topic> --timeout 10s -- "tick freeze"
mc-dev-serve exec wt-<topic> --timeout 10s -- "tick step 20"
mc-dev-serve exec wt-<topic> --timeout 10s -- "plugins"

# 5d. Read the structured diagnostics, not the raw log.
mc-dev-serve logs wt-<topic> --limit 5 --tail 20 --json

# 5e. Reset to the clean snapshot (< 0.5s) and run the regression again.
mc-dev-serve reset wt-<topic> --json
```

MCP equivalents: `dev_serve_deploy`, `dev_serve_exec`, `dev_serve_logs`,
`dev_serve_reset`.

Diagnose loop:

1. `logs` returns ranked Top-N diagnostics instead of the raw log: build
   failures (`gradle-compile`, `maven-compile`, `cargo-compile`), runtime
   failures (`java-stacktrace`, `rust-panic`) and `watchdog` reports, each with
   a file, a line and an occurrence count.
2. Fix the root cause in the worktree. Never silence a failure, never relax an
   assertion to make a run green.
3. Deploy again and repeat until `logs` reports no diagnostics you introduced.
4. `reset` restores the world in under 0.5 s, so the regression always starts
   from a known state.

## Step 6 — Exclusive load benchmark

The benchmark must be exclusive: stop or avoid every other instance in the
container, then run:

```bash
mc-dev-serve bench wt-<topic> --bots 10 --scenario idle-load \
  --duration 30s --profiler auto --top 5 --out /work/bench/wt-<topic> --json
```

MCP equivalent: `dev_serve_bench`.

Read the result like this:

- `benchmarkValid`: `true` only for an exclusive run. `--allow-shared` runs next
  to other instances and never yields a valid baseline.
- `mspt`: P50 / P95 / P99 tick durations. Regressions are judged on P95 and P99.
- `memory`: the memory trend over the run, not a single sample.
- `hotspots`: the Top-N Spark or JFR hotspots (`--profiler auto|spark|jfr|none`).
- `foliaExceptions`: cross-thread violations on Folia, which are hard failures.
- `reportPath`: the complete JSON report; read it only when the summary is not
  enough.

The daemon refuses a second concurrent benchmark, so two agents cannot pollute
each other's numbers.

## Step 7 — Mandatory Human Verification & AI Disclosure Gate

**This gate is mandatory. Nothing in this pipeline publishes on its own.**
An AI agent must stop here and hand the result to a human. Publishing to
Modrinth, Hangar, SpigotMC, GitHub Releases or any other public channel is
forbidden until every box below is ticked by a human.

### Human verification checklist

- [ ] **Real client verification**: a human joined with a real game client on
      the target version and exercised the changed feature by hand (visuals,
      sounds, GUI, resource pack download prompt, no missing-texture errors).
- [ ] **Clean-run confirmation**: `mc-dev-serve logs <id> --json` shows no
      diagnostics introduced by this change, and `mc-dev-serve reset` followed
      by a second run is still clean.
- [ ] **Benchmark confirmation**: an exclusive `bench` run with
      `benchmarkValid: true`, no Folia cross-thread exceptions, and MSPT P95
      within the agreed budget.
- [ ] **Multi-version check**: the plugin loads on every server version and core
      the release claims to support.
- [ ] **Config and migration check**: default config, permission nodes and data
      migrations behave on an existing installation, not only a fresh one.
- [ ] **Licence compliance**: every added texture, model, sound and code snippet
      is original or covered by a licence compatible with the project, and the
      third-party notices are updated.
- [ ] **Version and changelog**: the release version, changelog and dependency
      pins are final and reviewed.
- [ ] **Secret scan**: no token, cookie, private key, local path or credential
      appears in the artifact, the repository or the changelog.

### AI disclosure checklist

- [ ] **Disclosure statement**: the release notes state that AI agents
      contributed to the change, in the wording the target platform requires.
- [ ] **Platform rules re-read**: the Modrinth / Hangar / SpigotMC AI policy
      that applies today was checked, and the release complies with it.
- [ ] **Human accountability**: a named human reviewed the diff, owns the
      release and is reachable for the support thread.
- [ ] **No automatic publishing**: the publishing command is run by a human. An
      agent may prepare the changelog and the artifacts, never the release
      button.

### Sign-off

| Field | Value |
| --- | --- |
| Reviewer (human) | |
| Date | |
| Instance / worktree | |
| Commit | |
| Verification evidence (logs, bench report) | |
| AI disclosure added to release notes | yes / no |
| Publishing approved | yes / no |

## Failure handling

- A failing step stops the pipeline. Do not continue to the benchmark or the
  gate with a red step.
- Report the failing command, its exit code, the `--json` document and the raw
  log path; never summarise away an error.
- If a container-level problem blocks the run (port exhaustion, cache permission,
  missing core download), stop and hand the state to the human instead of
  improvising around the sandbox.
