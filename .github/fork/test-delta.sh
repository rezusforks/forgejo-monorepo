#!/usr/bin/env bash
# test-delta.sh — the hermetic tests of the fork's delta: the SDK generator
# (its coverage gate: every generated `fj api` command has exactly one
# generated test, gen/main_test.go) and the fj command package (polished
# surface pins). No server needed.
#
# Called from sync-validate.sh [3.5/4] (pre-push on every sync) and from
# ci.yml (on every PR) — one definition, two checkpoints. The container
# integration suite is the other tier (ci.yml, fj/tests/integration).
set -uo pipefail

SDK_DIR="$(pwd)/staging/src/forgejo.org/client-go"
FJ_DIR="$(pwd)/staging/src/forgejo.org/fj"
STATUS=0

# Explicit -timeout: a hung test must fail the gate, not stall it.
# the root entrypoints build from the root module: cmd/fj proves the
# replace graph, cmd/fj-mcp is the MCP binary — an SDK bump that breaks
# pkg/mcp's exported API must fail here, never ship a broken binary
go build ./cmd/fj ./cmd/fj-mcp || STATUS=1
(cd "$SDK_DIR" && go test -timeout=120s ./...) || STATUS=1
(cd "$FJ_DIR" && go test -timeout=120s ./pkg/...) || STATUS=1
# the integration package compiles and its instance-free audit (fixture ↔ rule
# table) runs here; the live suites skip without an instance.
(cd "$FJ_DIR" && go test -timeout=120s ./tests/integration/...) || STATUS=1
exit $STATUS
