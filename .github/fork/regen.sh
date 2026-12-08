#!/usr/bin/env bash
# regen.sh — the ONE definition of "regenerate every generated output".
#
# Called from sync-validate.sh [1/4] (the sync commits the result on top of
# the merge) and from ci.yml (which diffs the result against the committed
# tree — a stale zz_generated_* file fails the PR). Keeping the invocation in
# one script is what lets those two homes never diverge.
#
# Inputs:  templates/swagger/v1_json.tmpl   (the committed swagger template)
#          .github/fork/specstrip           (order-stable template → spec)
#          staging/src/forgejo.org/client-go/gen  (+ gen/polish.json)
# Outputs: client-go/spec/swagger.json, client-go/zz_generated_*.go,
#          fj/pkg/cmd/zz_generated_commands.go, zz_generated_polished.go,
#          fj/tests/integration/zz_generated_integration_test.go,
#          fj/pkg/mcp/zz_generated_mcp.go (the MCP surface, issue #206),
#          fj/tests/integration/zz_generated_mcp_test.go.
set -euo pipefail

SDK_DIR="$(pwd)/staging/src/forgejo.org/client-go"
FJ_DIR="$(pwd)/staging/src/forgejo.org/fj"
SWAGGER_TEMPLATE="${SWAGGER_TEMPLATE:-templates/swagger/v1_json.tmpl}"

[ -f "$SWAGGER_TEMPLATE" ] || { echo "::error::no swagger template at $SWAGGER_TEMPLATE"; exit 2; }

# Order-stable strip: an unchanged template re-strips byte-identically, so
# the drift check is meaningful.
go run ./.github/fork/specstrip -out "$SDK_DIR/spec/swagger.json" "$SWAGGER_TEMPLATE"
(cd "$SDK_DIR" && go run ./gen -spec spec/swagger.json -out . \
  -cli-out "$FJ_DIR/pkg/cmd/" -test-out "$FJ_DIR/tests/integration/" \
  -polish-out "$FJ_DIR/pkg/cmd/" -cmd-test-out "$FJ_DIR/tests/integration/" \
  -mcp-out "$FJ_DIR/pkg/mcp/" -mcp-test-out "$FJ_DIR/tests/integration/")
