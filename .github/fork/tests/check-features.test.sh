#!/usr/bin/env bash
# Tests for check-features.sh — the feature→tool obligation matrix.
#
# Hermetic: a synthetic GIT repo skeleton (two commits — base spec and head
# spec — so pass 3's `git show BASE:...` path is exercised for real) plus a
# stub specstrip (the fixture specs are plain JSON; SPECSTRIP_CMD overrides
# the Go-strip with an identity copy). Scenarios:
#
#   1. green    — all declared obligations present, no base          → exit 0
#   2. red      — a code signature lost                              → exit 1
#   3. red      — a polished descriptor lost                         → exit 1
#   4. red      — a cli flag lost                                    → exit 1
#   5. red      — new spec op NOT in the generated layer (regen skipped) → exit 1
#   6. amber    — new spec params UNCLAIMED → exit 0 + feature-tasks.json
#   7. claimed  — claimed params attributed to the owning feature    → exit 0
#   8. absorbed — operationId renamed between base/head, ops_any ok,
#                 generated layer regen proven                       → exit 0
#
# Run: bash .github/fork/tests/check-features.test.sh
set -uo pipefail

PASS=0; FAIL=0
ok()   { PASS=$((PASS+1)); echo "  ok: $1"; }
fail() { FAIL=$((FAIL+1)); echo "  FAIL: $1" >&2; }

WORK=$(mktemp -d /var/tmp/cfx.XXXXXX)
trap 'rm -rf "$WORK"' EXIT
git config --global user.email t@local >/dev/null 2>&1 || true
git config --global user.name test >/dev/null 2>&1 || true
git config --global init.defaultBranch master >/dev/null 2>&1 || true

# stub specstrip: -out OUT IN → identity copy (fixture specs are plain JSON)
mkdir -p "$WORK/bin"
cat > "$WORK/bin/specstrip" <<'STUB'
#!/usr/bin/env bash
out=""; in=""
while [ $# -gt 0 ]; do case "$1" in -out) out="$2"; shift 2;; *) in="$1"; shift;; esac; done
cp "$in" "$out"
STUB
chmod +x "$WORK/bin/specstrip"
export PATH="$WORK/bin:$PATH"

mk_spec() { # mk_spec <file> <logsearch:0|1> <compare_params:0|1> <newop:0|1> <rerunop>
  local f="$1" ls="$2" cmpp="$3" newop="$4" rerunop="$5"
  {
    echo '{'
    echo ' "paths": {'
    echo '  "/repos/{o}/{r}/issues/{index}": {"patch": {"operationId": "issueEditIssue", "parameters": []}},'
    echo '  "/repos/{o}/{r}/statuses/{ref}": {"get": {"operationId": "repoGetCombinedStatusByRef", "parameters": []}},'
    echo '  "/repos/{o}/{r}/compare/{basehead}": {"get": {"operationId": "repoCompareDiff", "parameters": ['
    if [ "$cmpp" = 1 ]; then
      echo '    {"name": "verification", "in": "query"}, {"name": "files", "in": "query"}'
    else
      echo '    {"name": "owner", "in": "path"}'
    fi
    echo '  ]}},'
    echo '  "/repos/{o}/{r}/actions/jobs/{job_id}/logs": {"get": {"operationId": "repoGetActionJobLogs", "parameters": [{"name": "owner", "in": "path"}, {"name": "job_id", "in": "path"}'
    if [ "$ls" = 1 ]; then echo '    , {"name": "q", "in": "query"}, {"name": "qi", "in": "query"}, {"name": "format", "in": "query"}'; fi
    echo '  ]}},'
    echo '  "/repos/{o}/{r}/actions/jobs/{job_id}/rerun": {"post": {"operationId": "'"$rerunop"'", "parameters": []}},'
    if [ "$newop" = 1 ]; then
      echo '  "/repos/{o}/{r}/actions/secrets": {"get": {"operationId": "userListActionsSecrets", "parameters": []}},'
    fi
    echo '  "/repos/{o}/{r}/actions/workflows": {"get": {"operationId": "ListActionWorkflows", "parameters": []}}'
    echo ' } }'
  } > "$f"
}

# setup_fixture <dir> <head-logsearch> <head-compare_params> <head-newop> <head-rerunop> [dropsig] [droppolish] [dropflag] [dropgenop]
# Commits: c1 = base spec (no logsearch, no compare params, rerun = RerunActionJob,
# no secrets op); c2 = head spec (per args) + the tool files (mutations applied).
# dropgenop drops the regenerated identifier for the head-NEW operation
# (compare is NOT new between the fixture commits; the secrets op is).
setup_fixture() {
  local d="$1" ls="$2" cmpp="$3" newop="$4" rerunop="$5" dropsig="${6:-0}" droppolish="${7:-0}" dropflag="${8:-0}" dropgenop="${9:-0}" dropmcp="${10:-0}"
  mkdir -p "$d/.github/fork" "$d/staging/fj" "$d/staging/gen" "$d/tests" "$d/routers" "$d/charts/monorepo"
  ( cd "$d"
    git init -q
    git -c user.email=t@l -c user.name=t commit -q --allow-empty -m init
    mk_spec .github/fork/spec.tmpl 0 0 0 RerunActionJob
    git add -A && git -c user.email=t@l -c user.name=t commit -qm base
    mk_spec .github/fork/spec.tmpl "$ls" "$cmpp" "$newop" "$rerunop"
    echo "func createPullReviewCommentReply() {}" > routers/review.go
    [ "$dropsig" = 1 ] && echo "func unrelated() {}" > routers/review.go
    echo '{ "commands": [ {"name": "reply", "op": "repoCreatePullReviewCommentReply"} ] }' > staging/gen/polish.json
    [ "$droppolish" = 1 ] && echo '{ "commands": [] }' > staging/gen/polish.json
    mkdir -p staging/fjmcp
    printf 'Op: "repoCreatePullReviewCommentReply",\n' > staging/fjmcp/zz_generated_mcp.go
    [ "$dropmcp" = 1 ] && printf '// generated — surface emptied\n' > staging/fjmcp/zz_generated_mcp.go
    printf 'cmd.Flags().StringVar(&reply, "reply", "", "text")\ncmd.Flags().BoolVar(&resolve, "resolve", false, "")\nUse: "rerun <RUN>"\n' > staging/fj/pr.go
    [ "$dropflag" = 1 ] && printf 'Use: "other"\n' > staging/fj/pr.go
    { echo "// generated"
      echo "repogetactionjoblogs_x=1"
      echo "repoCreatePullReviewCommentReply_x=1"
      echo "reporerunactionjob_x=1"
      echo "repoCompareDiff_x=1"
      [ "$newop" = 1 ] && [ "$dropgenop" = 0 ] && echo "userlistactionssecrets_x=1"
      true; } > staging/fj/zz_generated_commands.go
    echo "func TestAPIPullReview(t *testing.T) {}" > tests/api_pull_review_test.go
    echo "name: monorepo" > charts/monorepo/Chart.yaml
    cat > .github/fork/features.yaml <<'FXYAML'
features:
  - id: review-reply
    operations_any: [repoCreatePullReviewCommentReply, issueEditIssue]
    code:
      - {file: routers/review.go, sig: "func createPullReviewCommentReply"}
    tools:
      polish: [repoCreatePullReviewCommentReply]
      mcp: [repoCreatePullReviewCommentReply]
      fj: {file: staging/fj/pr.go, contains: ["reply", "resolve"]}
      tests: [tests/api_pull_review_test.go]
  - id: action-rerun
    operations_any: [RerunActionRun, RerunActionJob, repoRerunActionJob]
    tools:
      fj: {file: staging/fj/pr.go, contains: ["rerun <RUN>"]}
  - id: monorepo-staging
    tools:
      chart: {file: charts/monorepo/Chart.yaml, contains: ["monorepo"]}
claims:
  - path_suffix: /actions/jobs/{job_id}/logs
    params: [q, qi, format]
    feature: action-log-search
    issue: 170
FXYAML
    git add -A && git -c user.email=t@l -c user.name=t commit -qm head
  )
}

run_check() { # run_check <dir> [extra args to check-features.sh]
  local d="$1"; shift
  ( cd "$d" && \
    SWAGGER_TEMPLATE=.github/fork/spec.tmpl \
    GEN_COMMANDS=staging/fj/zz_generated_commands.go \
    POLISH_JSON=staging/gen/polish.json \
    MCP_JSON=staging/fjmcp/zz_generated_mcp.go \
    TASKS_OUT=manifests/feature-tasks.json \
    bash "$SCRIPT" "$@" 2>&1; echo "RC=$?" )
}
TESTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$TESTS_DIR/../check-features.sh"
export SPECSTRIP_CMD="specstrip"              # on PATH → the stub (array form in the script)

echo "# scenario 1: green matrix (passes 1+2, no base)"
D="$WORK/s1"; setup_fixture "$D" 0 0 0 RerunActionJob
OUT=$(run_check "$D"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 0 ] && ! grep -q "❌" <<< "$OUT"; then ok "green matrix exits 0"; else fail "expected clean green — rc $RC"; echo "$OUT" | grep "❌" | head -3; fi

echo "# scenario 2: lost code signature → red"
D="$WORK/s2"; setup_fixture "$D" 0 0 0 RerunActionJob 1
OUT=$(run_check "$D"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 1 ] && grep -q "code signature lost" <<< "$OUT"; then ok "lost code signature blocks (rc 1)"; else fail "signature loss did not block — rc $RC"; fi

echo "# scenario 3: lost polish descriptor → red"
D="$WORK/s3"; setup_fixture "$D" 0 0 0 RerunActionJob 0 1
OUT=$(run_check "$D"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 1 ] && grep -q "polished surface lost" <<< "$OUT"; then ok "lost polish descriptor blocks (rc 1)"; else fail "polish loss did not block — rc $RC"; fi

echo "# scenario 4: lost cli flag → red"
D="$WORK/s4"; setup_fixture "$D" 0 0 0 RerunActionJob 0 0 1
OUT=$(run_check "$D"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 1 ] && grep -q "cli surface lost" <<< "$OUT"; then ok "lost cli flag blocks (rc 1)"; else fail "flag loss did not block — rc $RC"; fi

echo "# scenario 5: spec gained an op the generated layer lacks → red"
D="$WORK/s5"; setup_fixture "$D" 1 0 1 RerunActionJob 0 0 0 1
BASE=$(git -C "$D" rev-parse HEAD~1)
OUT=$(run_check "$D" "$BASE"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 1 ] && grep -q "userListActionsSecrets' missing from the generated fj layer" <<< "$OUT"; then ok "unregenerated new op blocks (rc 1)"; else fail "missing regen did not block — rc $RC"; echo "$OUT" | tail -6; fi

echo "# scenario 6: spec gained UNCLAIMED params → amber, exit 0, tasks emitted"
D="$WORK/s6"; setup_fixture "$D" 1 1 0 RerunActionJob
BASE=$(git -C "$D" rev-parse HEAD~1)
OUT=$(run_check "$D" "$BASE"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 0 ] && grep -q "UNCLAIMED new param 'verification'" <<< "$OUT"; then ok "unclaimed params are amber, gate stays green (rc 0)"; else fail "residue not emitted — rc $RC"; echo "$OUT" | tail -6; fi
if [ -f "$D/manifests/feature-tasks.json" ] && grep -q '"verification"' "$D/manifests/feature-tasks.json"; then
  ok "feature-tasks.json emitted with the residue tasks"
else
  fail "tasks manifest missing or incomplete"
fi

echo "# scenario 7: claimed params (job-log search) — attributed, no residue for them"
D="$WORK/s7"; setup_fixture "$D" 1 0 0 RerunActionJob
BASE=$(git -C "$D" rev-parse HEAD~1)
OUT=$(run_check "$D" "$BASE"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 0 ] && grep -q "claimed by action-log-search (issue #170)" <<< "$OUT"; then
  ok "claimed params attributed to the owning feature"
else
  fail "claim attribution broken — rc $RC"; echo "$OUT" | grep -E "claimed|UNCLAIMED" | head -4
fi
if [ -f "$D/manifests/feature-tasks.json" ]; then
  fail "no tasks file expected when everything is claimed"
else
  ok "no residue file when all new params are claimed"
fi

echo "# scenario 8: absorption rename — ops_any satisfied, regen proven"
D="$WORK/s8"; setup_fixture "$D" 0 0 0 repoRerunActionJob
BASE=$(git -C "$D" rev-parse HEAD~1)
OUT=$(run_check "$D" "$BASE"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 0 ] && grep -q "new op repoRerunActionJob" <<< "$OUT"; then
  ok "absorbed rename: ops_any satisfied + generated coverage proven"
else
  fail "absorption rename broke the matrix — rc $RC"; echo "$OUT" | grep "❌" | head -3
fi

echo "# scenario 9: lost MCP surface → red"
D="$WORK/s9"; setup_fixture "$D" 0 0 0 RerunActionJob 0 0 0 0 1
OUT=$(run_check "$D"); RC=$(sed -n 's/RC=//p' <<< "$OUT" | tail -1)
if [ "$RC" = 1 ] && grep -q "mcp surface lost" <<< "$OUT"; then ok "lost mcp surface blocks (rc 1)"; else fail "mcp loss did not block — rc $RC"; echo "$OUT" | grep "❌" | head -3; fi

echo ""
echo "check-features fixture: $PASS pass, $FAIL fail"
[ "$FAIL" -eq 0 ] || exit 1
