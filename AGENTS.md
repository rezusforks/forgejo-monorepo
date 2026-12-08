---
title: forgejo-monorepo
---

# forgejo-monorepo — orientation for agents

Our Forgejo distribution: a fork of Codeberg's `forgejo/forgejo` (the server) plus the `fj` CLI and
`client-go` SDK, the vendored chart with its overlay, and the workflows that keep all of it current —
one repository, released together. **Upstream is `codeberg.org/forgejo/forgejo`; fork issues and PRs live
in this repository — never file upstream from it.**

## How this repository is maintained — the patterns

This section is the map. The territory is the project wiki (next section): every detail lives there and
none of it is repeated here. Each pattern names what enforces it — the skill to load, or the gate that
will refuse the change made without it.

1. **Additive paths, never upstream conflicts.** What is ours lives where upstream has nothing:
   `staging/src/forgejo.org/{client-go,fj}`, `cmd/fj`, the chart overlay, `.github/`. A change *inside*
   an upstream file is the rare case and must be registered as a signature in `.github/fork/sync-validate.sh`
   — an unregistered delta vanishes at the next merge.
2. **Kept current by the `fork-maintenance` skill.** Upstream moves daily. Sync PRs, conflict resolution,
   patch signatures and the release branch's health are that skill's job — load it for any upstream-sync
   work (a red sync PR, a conflict, "why does our fork drift") rather than merging by hand; `harmostes`
   is its runtime.
3. **The tools are generated, not written.** `fj` and `client-go` derive from the server's own swagger
   template: spec → SDK method → `client-go/gen/polish.json` descriptor → command → live test. The
   same descriptor emits the MCP server (`fj/pkg/mcp` + `cmd/fj-mcp`): one tool per group, a
   `method` enum per command — proven by the same planned cases. Never hand-write an API-touching
   command, tool or test. The generator refuses what it cannot carry — that refusal is the signal to
   restate the descriptor, or to use a group's `extra` seam for a genuinely multi-operation command.
   Every change through this pattern ends with the wiki how-to's check list; the PR template asks
   for it.
4. **Everything derivable is regenerated from one place.** `.github/fork/regen.sh` is the single
   definition of "regenerate every output", and CI's drift check refuses a stale or hand-edited
   `zz_generated_*` file. Edit the sources — the descriptor, the template, the generator — never the output.
5. **An addon feature is an obligation, not a memory.** `.github/fork/features.yaml` declares each
   feature with its evidence (spec operationId, code signature, descriptor op, tests); the feature
   matrix in CI goes red when evidence is lost. Re-home the evidence; never delete the obligation.
6. **Gates, cheapest first — on a shared runner.** The hermetic tier (`.github/fork/test-delta.sh`,
   seconds) runs before every push; the live suite runs in CI on a container built from the checkout
   (about a quarter of an hour on one self-hosted runner). CI's `scope` job diffs the change first, so
   a documentation-only PR skips the heavy gates (shown as skipped — a record, never silence). The
   runner host is shared: locally, run the hermetic tier and targeted cases; the full live suite is
   CI's, or local only with no CI job in flight.
7. **This repository publishes artifacts; it does not deploy.** Image, chart and `fj` binary leave
   through GHCR tagged by the version grammar; who runs them, where, is the platform's IaC, outside here.

## Where the details live

The project wiki — <https://github.com/rezusforks/forgejo-monorepo.wiki.git> — is this repository's
intra-repo reference. Start at `Home`; the page you need, by task:

| when you are… | read |
|---|---|
| adding any capability | `how-to-add-a-feature` (the placement decision tree) |
| exposing an API feature in `fj` or `fj-mcp`, or changing the generator | `how-to-expose-an-api-feature-in-fj` and `how-to-expose-an-api-feature-in-fj-mcp` (the pattern, its refusals, its check list) |
| syncing with upstream, resolving a conflict | `how-to-keep-the-fork-updated`, `how-to-resolve-a-sync-conflict` — with the `fork-maintenance` skill loaded |
| cutting a release, re-vendoring the chart, testing a build | `how-to-cut-a-release`, `how-to-re-vendor-the-chart`, `how-to-test-a-build` |
| looking up a component, a path, a workflow, the version grammar | `reference-components`, `reference-repository-map`, `reference-workflows`, `reference-versioning` |
| asking why it is shaped this way | `explanation-architecture`, `explanation-design-principles`, `explanation-sync-model` |

Cross-repo knowledge — how this fork interacts with the platform's other repositories, Flux, the runner
fleet — belongs to the platform's llm-wiki, not to this file.

## Skills to load

`dev-workflow` for every change (the gate chain below governs it); `fork-maintenance` for
upstream-sync work; `forgejo` to operate a Forgejo instance through `fj` — the CLI this repository builds.


<!-- BEGIN dev-workflow (managed by the dev-workflow skill — re-run `adopt` to update) -->
## Development Workflow

This project uses **branch-based development**. No change lands on the
default branch directly.

> **Cardinal rule:** before making any change, load and follow the
> `dev-workflow` skill (`/skill:dev-workflow`). Every change flows:
>
> **issue → branch → green CI → merged PR**
>
> Never `git commit` or `git push` to the default branch (`rezus/dev`).
> Never force-push (`--force` / `--force-with-lease`) to the default branch —
> on Codeberg this is absolute: `main`/`master` must never be overwritten.
> Always rebase the feature branch onto the default before merging.
> Never change platform/repository rules (branch protection, force-push
> settings, merge-strategy constraints) to work around merge requirements.
> Never merge a PR whose CI is red. A change is not done until the PR is
> merged and CI is green on the default branch.
> Only optimal implementations are accepted — no workarounds at any level
> (code, tests, CI, tooling, configuration). If a proper fix is blocked,
> surface the blocker on the issue.
>
> The full pipeline and an adversarial review run **once, at merge time**, on
> the declared-ready head SHA — every push before that runs the fast tier
> only. `dw_merge_readiness` verifies the chain before any merge.
>
> **Local-first:** the fast tier (lint, build, unit tests) is a *local
> mirror* — run it green (`dw_preflight`) before **every** push, first push
> and re-pushes alike; the tests are its mandatory core. CI re-runs the
> mirror on a clean runner to catch environment drift, not to discover
> basic breakage. Only checks that cannot or must not run locally are
> first executed by CI — external-service integration and infra matrices
> cannot run locally; **GPU workloads must not**: CI hosts share their
> GPUs across jobs, and a local GPU run contends with CI and breaks it —
> so GPU jobs are CI-only by policy, never run locally, GPU or no GPU.

### CI discipline (quality gates)

"CI green" means the **test suite** passes, not merely that it builds. Two
gates hold for every change:

- **Local-first — the fast tier runs locally before every push.** Lint,
  build, and unit tests are all laptop-runnable, so they are green locally
  BEFORE any `git push` (`dw_preflight` runs lint + build + tests in one
  shot; gate 9 of the skill — first push and every re-push alike; a step it
  reports *not detected* is run by hand). CI re-runs them on a clean runner
  to catch environment drift — a red fast check that a laptop could have
  caught is wasted CI budget. Integration suites against external services
  and runner-class benchmarks cannot run locally; **GPU workloads must
  not** — CI-only by policy, because CI hosts share their GPUs across
  jobs and a local GPU run contends with CI and breaks it. Depth: the
  skill's `references/test-policy.md`.

- **Tests cover the change.** Unit tests are **mandatory** for every behavior
  the change adds or alters. If the project already has an integration-test
  suite, the change **extends** it for the paths it touches (never shrinks it).
  Tests must run in CI, not only locally. Load the `tdd` skill to write them.
- **CI instrumentation evolves with the project.** Run the project's declared
  test runner locally — the AGENTS.md command, the project's own convention
  — never a throwaway script you discard after verifying.
  Consolidation is the default: before creating any component — a tool, a CI
  job, a wiki page — quickly check that an equivalent doesn't already exist
  (tooling folders: `scripts/`, `tools/`, `bench/`) and extend it. Extend the
  existing suite; never create a parallel one.
- **CI code is expensive — a purpose runs once.** Before adding any test,
  job, or step to CI, audit the **entire** CI surface (all workflow files,
  plus the repo runners CI invokes: committed runners, Makefile targets) for a
  check that already achieves the same **purpose** — the defect it exists to
  catch, not its literal commands. If one exists, the new logic **moves** —
  manual → always-on in CI, local-only → wired into CI, fast → slow tier —
  and is never added a second time. A purpose has exactly one home: checks
  move between homes; they are never cloned, never dropped. State the audit
  result on the PR.
- **No undocumented coupling.** Avoid coupling between components unless it is
  part of the intended architecture. If coupling is unavoidable and not part
  of the documented design, record it in the wiki (`/skill:llm-wiki`) **before**
  the PR merges, per `COUPLING_POLICY` below.
- **CI checks are never removed — they shift.** When restructuring pipelines
  (splitting compound jobs, renaming to gate tokens, moving checks between
  tiers), every existing check must still exist somewhere in the repo's
  workflows. `dw_ci_conformance "origin/$(dw_default_branch)"` enforces this
  deterministically; genuine obsolescence is justified to the reviewer.
- **CI conformance (five invariants).** Platform-agnostic and shape-agnostic:
  I1 check equivalence · I2 matrix coherence · I3 justified non-suitability
  (`not-suitable:` markers) · I4 no silent divergence · I5 naming consistency
  (kebab tokens, contexts decompose to tokens, no free-text expansions).
  Run `dw_ci_conformance` after any commit touching workflow files.
  Depth: the skill's `references/invariants.md`.
- **Measurements live in CI, not on laptops.** A benchmark, A/B comparison, or
  quality eval relevant over time is wired into the slow tier as a **reusable**
  job (`workflow_dispatch`), not an ad-hoc script. One harness, many
  invocations — composite actions, reusable workflows — never copy-pasted jobs.
  Depth: the skill's `references/test-policy.md`.

Depth (what counts as coupling, detection heuristics, CI wiring) lives in the
skill's `references/ci-wiring.md` + `test-policy.md`.

### Project configuration

- **Platform:** `github`
- **Default branch:** `rezus/dev`
- **Branch naming:** `<type>/<issue#>-<slug>` — the issue number MUST appear in the
  branch name so the branch and issue stay linked.
- **Milestone convention:** `current`
- **CI watch:** `dw_watch_ci <PR>  (bounded: 10-min budget, 30-s refresh, live; budget hit = broken → diagnose)`
- **Test command:** `bash .github/fork/test-delta.sh` — the project-declared local mirror
  command. This line IS the declaration (project data, not skill doctrine —
  the skill never prescribes where your runner lives): edit it freely to the
  project's own convention (`make test`, `just check`, `pnpm test`, a runner
  binary — anything). `none` = deliberately no local suite (CI-only by
  design; surface gaps on the issue, never invent one).
- **Lint command:** `none` — same contract; part of the local
  mirror. `none` when lint lives inside the test chain (note the chain).
- **Build command:** `go build -o /dev/null ./cmd/fj` — same contract; part of the local
  mirror. `none` when the test command already builds.
  Session override for all three: `CI_TEST_COMMAND` / `CI_LINT_COMMAND` /
  `CI_BUILD_COMMAND` env vars. Adopt preserves declared values across
  re-adopts and only seeds absent ones.
- **Coupling policy:** `strict` — one of `strict` (default) /
  `documented-exceptions` / `legacy`; see the skill's `references/coupling.md`.
- **Safety level:** `none` — one of `none` (default) / `mcdc`.
  When `mcdc`, every boolean decision in changed code must achieve Modified
  Condition/Decision Coverage. See the skill's `mcdc.md`.
- **Merge method:** `squash`
- **Full pipeline:** `none` — slow-tier workflow(s) dispatched
  at ready declaration. `none` = the fast tier is the whole pipeline. On
  Forgejo set the workflow *name* if it differs from the filename.
- **CI conformance:** `advisory` — one of `advisory` (default) /
  `strict` (`.ci-conformance` file contains `strict`: violations fail the
  gate). See the skill's `references/invariants.md`.

### Before every change

1. **Consult the wiki** (`/skill:llm-wiki` `consult`/`read`) for the
   project's documented design — entities, concepts, ADRs — before framing
   the change. This is what "no undocumented coupling" judges against.
2. **Find the issue** — search open issues for the task. If none exists,
   create one with a clear title and acceptance criteria.
3. **Find the branch** tied to that issue (by number). If none, create it off
   the default branch and associate the issue with a milestone (projects
   without milestones: skip).
4. **Make the change** on the branch, **with its tests** (unit mandatory;
   extend integration tests if a suite exists; before adding a test or CI
   job, audit the whole CI for a same-purpose check — extend or move, never
   duplicate). Reference the issue in commits
   (`Fixes #<n>` / `Refs #<n>`). If the change adds coupling that is not part
   of the design, document it in the wiki first.
5. **Simplify** — re-read the diff. Can it be simpler? Remove dead code,
   collapse abstractions, eliminate speculative generality. A complex
   implementation is not optimal when a simpler alternative exists.
6. **Green locally before every push** — run the local CI mirror
   (`dw_preflight`: lint + build + tests — the same checks the fast tier
   runs) until green and the simplification pass is done; this gates the
   first push and every later re-push alike. The PR is the expensive
   step: it triggers CI on the forge, so it opens **once**, locally green.
7. **Re-simplify, then declare ready:** rebase onto the default branch,
   trigger the full pipeline on that SHA (`dw_trigger_full_pipeline` — sets
   the `full-pipeline` label) and watch it green; then request
   the adversarial review (`dw_request_review`) and wait for APPROVE.
8. **Merge only when merge-ready** — `dw_merge_readiness` verifies fast +
   full + review at the same head SHA — then delete the branch and close
   the issue.

**Review-thread close-out (Forgejo).** An adversarial review leaves inline
threads; the close-out is mechanical and native:

- As each fix lands, resolve the threads it addresses:
  `fj review resolve <PR> <COMMENT-ID>` — the resolved marker IS the
  close-out; the reviewer verifies the fix in the diff.
- When everything is done, reply once per thread on the SAME anchored
  comment (`fj review reply <PR> <COMMENT-ID> --body "…"`) carrying
  `path:line → fix SHA + one-line rationale` as the round record. Never
  open new anchored snippet comments per finding — each starts a NEW
  thread instead of answering the finding's.
- The reviewer — not the dev — closes threads it did not author, and
  queries `fj review comments <PR> <REVIEW>` (resolved markers) rather
  than downgrading for host-UI thread state.
- Client floor: these subcommands need an `fj` build with review thread
  support (`fj __complete review` must list `resolve|reply|comments`).
  On a stale client, surface the gap — never fall back to separate
  comments.

Depth: the skill's `references/review-threads.md` (hard rule 0).

A direct commit to the default branch requires an explicit user instruction,
recorded on the issue.
<!-- END dev-workflow -->
