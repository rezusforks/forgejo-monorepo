#!/usr/bin/env bash
# sync-validate.sh — invariant gates for the fork-maintenance mapping rows.
#
# Runs after every upstream merge, before the merge is pushed. The model:
#   ours ⊇ theirs must hold AND our delta must still build + be intact.
# Regen output (SDK, tidy) is EXPECTED here — the sync commits it on top of
# the merge before pushing. The image build (dev-build.yml) is the final gate.
#
# Usage: sync-validate.sh <merge-base-sha>   (run from the repo root)
set -euo pipefail

MERGE_BASE="${1:?usage: sync-validate.sh <merge-base-sha>}"
HEAD_SHA=$(git rev-parse HEAD)

SWAGGER_TEMPLATE="templates/swagger/v1_json.tmpl"
# Absolute paths: the regen below runs from inside $SDK_DIR, so relative
# FJ_DIR paths used to resolve nowhere — and writeFile swallows errors, so
# the CLI/test outputs silently never regenerated in CI. Absolute fixes
# that and keeps -polish-out honest for the descriptor layer.
SDK_DIR="$(pwd)/staging/src/forgejo.org/client-go"
FJ_DIR="$(pwd)/staging/src/forgejo.org/fj"

# Delta signatures — upstream-touched files where our modifications must
# survive every merge. If a signature disappears, the merge dropped our
# delta: fail loudly instead of shipping an upstream-only tree.
SIGNATURES=(
  "go.mod|forgejo.org/client-go => ./staging/src/forgejo.org/client-go"
  "go.mod|forgejo.org/fj => ./staging/src/forgejo.org/fj"
  # review-thread API delta (#115/#118, #119): reply + resolve + in_reply_to
  "modules/structs/pull_review.go|CreatePullReviewCommentReplyOptions"
  "modules/structs/pull_review.go|InReplyTo int64"
  "routers/api/v1/api.go|m.Post(\"/replies\", reqToken(), mustNotBeArchived(), bind(api.CreatePullReviewCommentReplyOptions{})"
  "routers/api/v1/api.go|/resolutions"
  "routers/api/v1/repo/pull_review.go|createPullReviewCommentReply"
  "routers/api/v1/repo/action.go|LoadRunsAttributes"
  "models/actions/run.go|func LoadRunsAttributes"
  # (#232): the GitHub release must be created by a real actor — a release
  # created with the workflow's GITHUB_TOKEN fires no on:release workflows
  # (GitHub suppresses GITHUB_TOKEN events), which kept publish-npm dead.
  ".github/workflows/release.yml|secrets.SYNC_TOKEN"
  # (#234): the runner image carries no zip binary — windows archives are
  # python3 zipfile, and one leg failing must not cancel the other five
  ".github/workflows/release.yml|zipfile.ZIP_DEFLATED"
  ".github/workflows/release.yml|fail-fast: false"
  # (#220): the review-comment diff producer must be drained before the
  # function returns, or v17's Close() panics mid-response
  "services/pull/review.go|RZ(#220): the diff producer must finish before this function returns"
  # unbounded-listing guard (#164): FindAndCount must paginate an absent page,
  # like Find. Upstream's `page >= 1` condition drops the LIMIT for requests that
  # omit `page` — the shape GetListOptions produces — so a 33k-run listing answers
  # ~66 MB and OOMs the app pod (live: restart #1, confirmed by port-forward).
  # Needle is the marker inside the FindAndCount guard: `if page == 0` also
  # appears in Find, so a plain needle cannot tell the two functions apart.
  # Second line of defense: models/db/list_test.go TestFindAndCountPaginatesWithoutPage.
  "models/db/list.go|RZ(#164): an absent page must paginate like Find"
  "routers/api/v1/repo/pull_review.go|CreatePullReviewCommentResolution"
  "services/convert/pull_review.go|codeConversationHeadID"
  "services/convert/pull_review.go|LoadResolveDoers"
  "templates/swagger/v1_json.tmpl|\"in_reply_to\""
  "tests/integration/api_pull_review_test.go|TestAPIPullReviewCommentReplyResolve"
  # actions run-ID fallback route (#136): /actions/runs/{id} → canonical index URL
  "routers/web/web.go|}, actions.RunIDFallback)"
  "routers/web/repo/actions/run_id_fallback.go|func RunIDFallback"
)

echo "== [1/4] regen (always — the committed outputs must match the generator) =="
# The outputs derive from the swagger template, the generator and the polish
# descriptor. The input-diff gate (MERGE_BASE..HEAD) that used to sit here
# has a blind spot a walk can never see past: a CONFLICT-PR merge (e.g. #197,
# 2026-12-06) lands a generator change on the line WITHOUT a delegate pass,
# so the line tip itself carries generator+test in one commit and stale
# zz_generated_* output from the old generator. Every later walk then
# computes "inputs unchanged" against that tip and skips the regen — the
# stale output fails the delta tests forever (3 of 279 generated --repo
# flags lost their -r). Regen is idempotent and byte-stable (the strip is
# order-stable), so running it on every validation is a no-op when the tree
# is honest and the FIX when it is not.
bash .github/fork/regen.sh

echo "== [2/4] go mod tidy =="
go mod tidy

echo "== [3/4] build the delta (staging modules + root cmd) =="
(cd "$SDK_DIR" && go build ./...)
(cd "$FJ_DIR" && go build ./...)
go build -o /dev/null ./cmd/fj   # -o /dev/null: a root-level ./fj binary collides with the fj module path

echo "== [3.5/4] behavioral gate: delta unit tests + generated-layer coverage =="
# Signatures prove the delta's TEXT survived the merge; this proves the
# FEATURES still work and that every generated `fj api` command keeps its
# test (gen/main_test.go). Hermetic (no server) — the container integration
# suite runs post-push in ci.yml; this runs PRE-push, blocking the direct
# mapping-row push. One definition, shared with ci.yml.
bash .github/fork/test-delta.sh

echo "== [4/5] feature matrix (features.yaml — identity + tool coverage + spec-diff) =="
# Deterministic feature→tool obligations: every addon feature's spec identity,
# polished/generated CLI surface, chart markers and tests are re-proven on THIS
# line at every merge. Red = a declared obligation was lost (blocks the push).
# Amber = unclaimed upstream parameters, emitted to manifests/feature-tasks.json
# (the generative residue — implement on the trunk, then graduate into the
# manifest). The merge-base enables the spec-diff pass.
bash .github/fork/check-features.sh "$MERGE_BASE"

echo "== [5/5] delta signatures intact =="
FAILED=0
for sig in "${SIGNATURES[@]}"; do
  FILE="${sig%%|*}"; NEEDLE="${sig#*|}"
  if grep -qF "$NEEDLE" "$FILE"; then
    echo "  ok: $FILE contains our delta"
  else
    echo "::error::signature lost: '$NEEDLE' no longer in $FILE — the merge dropped our delta"
    FAILED=1
  fi
done
[ "$FAILED" -eq 0 ] || exit 1
echo "validated — invariant holds (ours ⊇ theirs, delta builds and is intact)"
