---
name: core-parity-fix-pipeline
description: Server core parity fix pipeline. Uses mc-spec, a git worktree, a same-container oracle/target pair, mc-dev-serve diff with the builtin Vanilla parity scenarios and BloodCraft packet traces to reproduce and fix a server core divergence, then re-verifies until the diff verdict is pass and stops at a mandatory human verification and AI disclosure gate before opening a pull request against an external open-source core. Use when a non-Vanilla core diverges from Vanilla or Paper behaviour, or when preparing an upstream pull request.
---

# Server Core Parity Fix Pipeline

This skill fixes a behavioural divergence between a reference server (the
**oracle**) and a server core under development (the **target**), both running
side by side in one container. Every conclusion comes from a diff report, a
packet trace or a log line, never from reading the other implementation and
guessing.

## When to use this skill

- A core (for example PumpkinMC) disagrees with Vanilla or Paper on block
  state, entity position, pullbacks, tick count or packet content.
- A parity regression appeared after an upstream merge.
- Preparing a pull request against an external open-source core
  (PumpkinMC, Paper, Folia) that fixes such a divergence.

## Preconditions

- Daemon reachable: `mc-dev-serve health --json` (or `MC_DEV_SERVE_URL`).
- `mc-spec`, `bloodcraft` (or `BLOODCRAFT_BIN`), `git` and `mc-dev-serve` on PATH.
- The target core source lives in its own `git worktree`; never patch a
  checkout another agent is working in.

## Step 1 — Read the Vanilla behaviour and protocol spec with mc-spec

```bash
# Stage 1: index search (short hits only, keeps the context small).
mc-spec search "PlayerMoveC2SPacket" --version 1.21.4
mc-spec search "water spread" --version 1.21.4

# Stage 2: read the one hit you need in full.
mc-spec show <hit-id>

# Cross-version differences: query both versions and compare the two hits.
mc-spec search "<behaviour>" --version 1.21.4
mc-spec search "<behaviour>" --version 1.20.4
```

Rules:

- Search first, read second; never paste a whole API page into the context.
- Write down the exact expected value (block state, coordinate, tick, packet
  field) **before** running the diff, so the report confirms or refutes a
  prediction instead of producing an interpretation.
- Use `mc-spec --help` for the exact flags of the installed version.

## Step 2 — Isolate the core branch in a git worktree

```bash
git worktree add -b fix/<parity-topic> ../wt-parity-<topic> origin/main
cd ../wt-parity-<topic>
```

Rules:

- Never work on `main` or `master`.
- One divergence per worktree: the diff report, the branch and the PR then
  describe exactly one behaviour.

## Step 3 — Start the oracle and the target in the same container

```bash
# Oracle: the reference implementation.
mc-dev-serve start --id oracle-paper --core paper --version 1.21.4 \
  --memory 1024 --cpus 2 --seed 1234 --json

# Target: the core under development.
mc-dev-serve start --id target-pumpkin --core pumpkin --version 1.21.4 \
  --memory 1024 --cpus 2 --seed 1234 --json
```

Rules:

- Both sides must share the same seed, the same game version and the same
  deterministic world settings; otherwise the diff compares two different
  worlds.
- The daemon allocates distinct game and RCON ports per instance, so the pair
  runs side by side without port conflicts.
- `--core vanilla` is the strictest oracle; `--core paper` is the practical one
  when the target aims at Paper compatibility.

## Step 4 — Reproduce the divergence with `mc-dev-serve diff`

```bash
# One builtin scenario.
mc-dev-serve diff oracle-paper target-pumpkin \
  --scenario movement-zero-pullback --top 5 --out /work/diff/parity --json

# A custom scenario file (YAML or JSON), or a builtin by explicit name.
mc-dev-serve diff oracle-paper target-pumpkin \
  --scenario ./scenarios/water-spread.yaml --top 5 --out /work/diff/parity --json

# Every builtin scenario in one run.
mc-dev-serve diff oracle-paper target-pumpkin --all-builtins \
  --top 5 --out /work/diff/parity --json
```

MCP equivalent: `dev_serve_diff` with
`{"oracle":"oracle-paper","target":"target-pumpkin","scenario":"movement-zero-pullback","top":5,"out":"/work/diff/parity"}`.

The five builtin Vanilla parity scenarios:

| Scenario | What it compares |
| --- | --- |
| `movement-zero-pullback` | Player movement, position and server pullbacks |
| `block-place-break` | Block placement and breaking state |
| `redstone-piston-pulse` | Redstone power and piston extend/retract |
| `fluid-water-flow` | Water source placement and flow reach |
| `inventory-container-sync` | Inventory clicks and container contents |

How the diff works:

- Both sides run BloodCraft concurrently with the same scenario, so both
  clients see the same server ticks.
- BloodCraft is driven as
  `bloodcraft run --host <host> --port <port> --trace-packets <trace.jsonl> --scenario <name> --steps <steps.json>`;
  the packet traces are the evidence.
- The result carries `verdict` (`pass` or `fail`), `counts` per category
  (`blocks`, `entities`, `pullbacks`, `packets`, `conditions`), `topDiffs` (the
  ranked Top-N differences), `metrics` (what each side produced) and the paths of
  the complete report and both traces. Read `reportPath` only when the Top-N
  summary is not enough.

Custom scenario files are declarative YAML or JSON: named steps, the conditions
each step waits for, and the comparisons to run. Keep one scenario per
divergence and commit it next to the fix when the project accepts tests.

## Step 5 — Fix the target core and re-verify until the verdict is pass

```bash
# Build the target core, then replace the artifact and restart it.
mc-dev-serve deploy target-pumpkin --file build/pumpkin \
  --kind core --strategy restart --json

# Reset both sides to a clean world, then re-run the diff.
mc-dev-serve reset oracle-paper --json
mc-dev-serve reset target-pumpkin --json
mc-dev-serve diff oracle-paper target-pumpkin \
  --scenario movement-zero-pullback --top 5 --out /work/diff/parity --json
```

MCP equivalents: `dev_serve_deploy`, `dev_serve_reset`, `dev_serve_diff`.

The loop:

1. Read `topDiffs`: each entry is a `blocks`, `entities`, `pullbacks`,
   `packets` or `conditions` difference with the oracle value, the target value,
   the distance or delta and a reason.
2. Fix the root cause in the target core. Never special-case the scenario, never
   weaken a tolerance to hide a divergence.
3. `deploy --kind core --strategy restart`, `reset` both sides, run the diff
   again.
4. Repeat until `verdict` is `"pass"`, then re-run `--all-builtins` to prove
   the fix did not trade one divergence for another.
5. Keep the failing report and the passing report: they are the evidence the
   pull request needs.

## Step 6 — Mandatory Human Verification & AI Disclosure Gate

**This gate is mandatory. An AI agent never opens a pull request against an
external open-source core on its own.** Stop here and hand the result to a
human. Every box below must be ticked by a human before `gh pr create` or any
other upstream action.

### Human verification checklist

- [ ] **Real client verification**: a human joined the oracle and the target
      with a real game client and confirmed the behaviour by hand, not only
      through the automated scenario.
- [ ] **Parity evidence attached**: the failing and the passing diff reports,
      with `verdict`, `counts`, `topDiffs`, the trace files and the scenario
      file, are attached to the pull request.
- [ ] **Full suite green**: `--all-builtins` passes, the project's own test
      suite passes, and the change was checked on every version the project
      supports.
- [ ] **Minimal diff**: the patch fixes one behaviour, contains no unrelated
      refactor, no debug output and no commented-out code.
- [ ] **Upstream contribution guide**: the repository's `CONTRIBUTING` guide,
      commit style, DCO/CLA requirement and review process were read and
      followed.
- [ ] **Upstream tests added**: the project has a test suite and the fix adds a
      regression test in the project's own style.
- [ ] **Licence compatibility**: the patch is compatible with the upstream
      licence and copies no code from an incompatible source.
- [ ] **Secret scan**: no token, credential, local absolute path or private log
      is part of the patch.

### AI disclosure checklist

- [ ] **Disclosure statement**: the pull request states that AI agents helped
      produce the patch, in the wording the project's contribution guide or AI
      policy requires.
- [ ] **Policy re-read**: the upstream project's AI policy was checked today,
      and the pull request complies with it (some projects refuse AI-authored
      patches outright).
- [ ] **Human accountability**: a named human reviewed every line, answers the
      review comments and owns the follow-up.
- [ ] **No automatic submission**: a human opens the pull request, replies to
      reviewers and decides about upstreaming. An agent may prepare the branch,
      the evidence and the description, never submit it.

### Sign-off

| Field | Value |
| --- | --- |
| Reviewer (human) | |
| Date | |
| Upstream project and branch | |
| Oracle / target instances | |
| Commit | |
| Failing report / passing report | |
| AI disclosure added to the pull request | yes / no |
| Submission approved | yes / no |

## Failure handling

- A red step stops the pipeline: no pull request is prepared from an
  unreproduced or unverified divergence.
- Report the exact command, its exit code, the `--json` document and the report
  path; never summarise away a failure.
- If the divergence cannot be reproduced in the container (missing core build,
  missing oracle version, BloodCraft unable to connect), stop and hand the state
  to the human instead of guessing at a fix.
