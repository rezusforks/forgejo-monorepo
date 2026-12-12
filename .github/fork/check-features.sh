#!/usr/bin/env bash
# check-features.sh — the feature→tool obligation matrix, deterministic.
#
# Usage: check-features.sh [merge-base-sha]
#   (run from the repo root; merge-base enables pass 3 — the spec-diff
#    inventory. Called by sync-validate.sh as step [4/5], which receives
#    the merge-base from the harmostes mapping walk.)
#
# Reads .github/fork/features.yaml (override: FEATURES_FILE env).
# Exit codes: 0 = matrix closed (amber tasks allowed), 1 = a DECLARED
# obligation was lost (blocks the sync), 2 = config/usage error.
#
# Pass 1 SPEC IDENTITY (red): operations_any ≥1 in the swagger template;
#   code signatures grep-intact. Absorption renames are handled by the
#   any-list (upstream renamed RerunActionJob → repoRerunActionJob on v17).
# Pass 2 TOOL COVERAGE (red): polish entries in gen/polish.json, hand
#   polished command flags, chart markers, test files — checked against
#   THIS line's tree, so every major proves its own surfaces every sync.
# Pass 3 SPEC-DIFF (amber): only when the swagger template changed since
#   the merge-base. New operationIds must have reached the GENERATED fj
#   layer (regen skipped = red). New parameters on existing endpoints must
#   be claimed (features.yaml `claims:`) or they are written to
#   manifests/feature-tasks.json + ::warning — the generative residue that
#   agents/humans implement ON THE TRUNK (propagation carries it to every
#   major), then graduate the params into real feature obligations.
set -uo pipefail

REPO="$(pwd)"
FEAT="${FEATURES_FILE:-.github/fork/features.yaml}"
# Env-overridable paths — the hermetic fixture test points these at a
# synthetic skeleton; production defaults are the real repo layout.
SWAGGER_TEMPLATE="${SWAGGER_TEMPLATE:-templates/swagger/v1_json.tmpl}"
GEN_COMMANDS="${GEN_COMMANDS:-staging/src/forgejo.org/fj/pkg/cmd/zz_generated_commands.go}"
POLISH_JSON="${POLISH_JSON:-staging/src/forgejo.org/client-go/gen/polish.json}"
MCP_JSON="${MCP_JSON:-staging/src/forgejo.org/fj/pkg/mcp/zz_generated_mcp.go}"
TASKS_OUT="${TASKS_OUT:-manifests/feature-tasks.json}"

# SPECSTRIP_CMD: overridable for hermetic tests (the fixture specs are plain
# JSON — a stub copy replaces the Go-strip).
if [ -z "${SPECSTRIP_CMD:-}" ]; then SPECSTRIP_CMD=(go run ./.github/fork/specstrip); else SPECSTRIP_CMD=($SPECSTRIP_CMD); fi

[ -f "$FEAT" ] || { echo "::error::no feature manifest at $FEAT"; exit 2; }
command -v yq >/dev/null || { echo "::error::yq required (mikefarah v4)"; exit 2; }
command -v jq >/dev/null || { echo "::error::jq required"; exit 2; }

RED=0; AMBER=0; GREEN=0
red()   { RED=1;   echo "  ❌ $*"; }
amber() { AMBER=$((AMBER+1)); echo "  ⚠️  $*"; }
ok()    { GREEN=$((GREEN+1)); echo "  ✓ $*"; }

# claim_for <path> <param> → "feature (issue #N)" or empty. Claims match by
# path suffix (the spec paths carry the /api/v1-independent repo prefix) +
# exact param name.
claim_for() {
  local path="$1" param="$2"
  local n j suf params feat issue m k
  # pre-graduation: claims (planned, tracked by an issue)
  n=$(yq -r '.claims | length' "$FEAT" 2>/dev/null || echo 0)
  for ((j = 0; j < n; j++)); do
    suf=$(yq -r ".claims[$j].path_suffix" "$FEAT")
    params=$(yq -r ".claims[$j].params | join(\" \")" "$FEAT")
    feat=$(yq -r ".claims[$j].feature" "$FEAT")
    issue=$(yq -r ".claims[$j].issue" "$FEAT")
    case "$path" in
      *"$suf")
        if [[ " $params " == *" $param "* ]]; then echo "$feat (issue #$issue)"; return; fi ;;
    esac
  done
  # post-graduation: the feature row already declares this param's obligation
  m=$(yq -r '.features | length' "$FEAT")
  for ((k = 0; k < m; k++)); do
    suf=$(yq -r ".features[$k].params_covered.suffix // \"\"" "$FEAT")
    [ -n "$suf" ] || continue
    params=$(yq -r ".features[$k].params_covered.params | join(\" \")" "$FEAT")
    case "$path" in
      *"$suf")
        if [[ " $params " == *" $param "* ]]; then echo "$(yq -r ".features[$k].id" "$FEAT") (graduated)"; return; fi ;;
    esac
  done
}

echo "== feature matrix ($FEAT) =="
N=$(yq '.features | length' "$FEAT")
echo "  features declared: $N"

# ── Pass 1 + 2: per-feature identity and coverage ──────────────────────────
for i in $(seq 0 $((N - 1))); do
  ID=$(yq -r ".features[$i].id" "$FEAT")
  # generation scoping: a row may declare `lines:` (e.g. [v18]) — upstream
  # absorbs fork endpoints and renames them, so a feature's code/tools exist
  # only on the lines that carry that generation. Skip rule: the branch's
  # line (rezus/forgejo-<N>) must be declared; on the trunk / a PR checkout
  # (no line) the row still checks when this tree's spec actually carries
  # one of its operations_any — evidence, not guesswork. A skipped row
  # states nothing HERE — it is not red.
  LINE=$(git branch --show-current 2>/dev/null | sed -n 's/^rezus\/forgejo-/v/p')
  DECLARED=$(yq -r ".features[$i].lines // [] | join(\",\")" "$FEAT")
  if [ -n "$DECLARED" ]; then
    if [ -n "$LINE" ] && ! printf '%s' ",$DECLARED," | grep -qF ",$LINE,"; then
      echo " ─ $ID (skipped — generation [$DECLARED], this line is $LINE)"
      continue
    fi
    if [ -z "$LINE" ]; then
      OPS=$(yq -r ".features[$i].operations_any // [] | join(\" \")" "$FEAT")
      FOUND=0
      for _op in $OPS; do grep -qF "$_op" "$SWAGGER_TEMPLATE" && FOUND=1 && break; done
      if [ "$FOUND" = 0 ]; then
        echo " ─ $ID (skipped — generation [$DECLARED], no ops in this tree's spec)"
        continue
      fi
    fi
  fi
  echo " ─ $ID"

  # pass 1a: spec identity — ≥1 of operations_any in the swagger template
  OPS=$(yq -r ".features[$i].operations_any // [] | join(\" \")" "$FEAT")
  if [ -n "$OPS" ]; then
    HIT=0
    for OP in $OPS; do
      if [ -f "$SWAGGER_TEMPLATE" ] && grep -qF "\"$OP\"" "$SWAGGER_TEMPLATE"; then HIT=1; break; fi
    done
    if [ "$HIT" = 1 ]; then ok "  spec: operationId present"; else red "spec identity lost: none of [$OPS] in $SWAGGER_TEMPLATE"; fi
  fi

  # pass 1b: code signatures
  NC=$(yq -r ".features[$i].code // [] | length" "$FEAT")
  for c in $(seq 0 $((NC - 1))); do
    F=$(yq -r ".features[$i].code[$c].file" "$FEAT"); S=$(yq -r ".features[$i].code[$c].sig" "$FEAT")
    if [ -f "$F" ] && grep -qF "$S" "$F"; then ok "  code: $F"; else red "code signature lost: '$S' not in $F"; fi
  done

  # pass 2a: polish descriptor coverage
  NP=$(yq -r ".features[$i].tools.polish // [] | length" "$FEAT")
  for p in $(seq 0 $((NP - 1))); do
    OP=$(yq -r ".features[$i].tools.polish[$p]" "$FEAT")
    if [ -f "$POLISH_JSON" ] && grep -qF "\"op\": \"$OP\"" "$POLISH_JSON"; then ok "  polish: $OP"; else red "polished surface lost: no descriptor op '$OP' in $POLISH_JSON"; fi
  done

  # pass 2b: hand-polished command flags
  FJ=$(yq -r ".features[$i].tools.fj.file // \"\"" "$FEAT")
  if [ -n "$FJ" ]; then
    FJOK=1; FCOUNT=0
    mapfile -t NEEDLES < <(yq -r ".features[$i].tools.fj.contains // [] | .[]" "$FEAT")
    for NEEDLE in "${NEEDLES[@]}"; do
      [ -n "$NEEDLE" ] || continue
      FCOUNT=$((FCOUNT + 1))
      grep -qF "\"$NEEDLE\"" "$FJ" 2>/dev/null || { FJOK=0; red "cli surface lost: '$NEEDLE' flag not in $FJ"; }
    done
    [ "$FJOK" = 1 ] && ok "  fj: $FJ ($FCOUNT flags)"
  fi

  # pass 2c: chart markers
  CH=$(yq -r ".features[$i].tools.chart.file // \"\"" "$FEAT")
  if [ -n "$CH" ]; then
    CHOK=1
    mapfile -t NEEDLES < <(yq -r ".features[$i].tools.chart.contains // [] | .[]" "$FEAT")
    for NEEDLE in "${NEEDLES[@]}"; do
      [ -n "$NEEDLE" ] || continue
      grep -qF "$NEEDLE" "$CH" 2>/dev/null || { CHOK=0; red "chart surface lost: '$NEEDLE' not in $CH"; }
    done
    [ "$CHOK" = 1 ] && ok "  chart: $CH"
  fi

  # pass 2d: test files
  NT=$(yq -r ".features[$i].tools.tests // [] | length" "$FEAT")
  for t in $(seq 0 $((NT - 1))); do
    T=$(yq -r ".features[$i].tools.tests[$t]" "$FEAT")
    if [ -f "$T" ]; then ok "  tests: $T"; else red "test coverage lost: $T missing"; fi
  done

  # pass 2e: MCP surface coverage (issue #206 — the descriptor pipeline's
  # third emission target; the generated tool must still expose the op)
  NM=$(yq -r ".features[$i].tools.mcp // [] | length" "$FEAT")
  for m in $(seq 0 $((NM - 1))); do
    OP=$(yq -r ".features[$i].tools.mcp[$m]" "$FEAT")
    if [ -f "$MCP_JSON" ] && grep -qF "Op: \"$OP\"" "$MCP_JSON"; then ok "  mcp: $OP"; else red "mcp surface lost: no generated method '$OP' in $MCP_JSON"; fi
  done
done

# ── Pass 3: spec-diff inventory (needs the merge-base) ─────────────────────
BASE="${1:-}"
if [ -z "$BASE" ]; then
  echo "  (no merge-base — spec-diff inventory skipped)"
elif git diff --quiet "$BASE" HEAD -- "$SWAGGER_TEMPLATE" 2>/dev/null; then
  echo "  spec unchanged since ${BASE:0:9} — diff inventory skipped"
else
  echo "  spec changed since ${BASE:0:9} — diff inventory"
  TMP=$(mktemp -d)
  git show "$BASE:$SWAGGER_TEMPLATE" > "$TMP/base.tmpl" 2>/dev/null \
    || echo "::warning::spec base unreadable at $BASE — inventory skipped"
  if [ -f "$TMP/base.tmpl" ]; then
    # Deterministic strip of BOTH spec versions (committed order/escaping),
    # then a jq inventory keyed by (method, path):
    #   "get /repos/{o}/{r}/x → OperationId | p1:query p2:body ..."
    "${SPECSTRIP_CMD[@]}" -out "$TMP/base.json" "$TMP/base.tmpl" >/dev/null 2>&1
    "${SPECSTRIP_CMD[@]}" -out "$TMP/head.json" "$SWAGGER_TEMPLATE" >/dev/null 2>&1
    inv() { jq -r '.paths | to_entries[] | .key as $p | .value | to_entries[] |
        select(.key as $m | ["get","post","put","patch","delete"] | index($m)) |
        (.key + " " + $p + " → " + (.value.operationId // "-") + " | " +
         ([((.value.parameters // []) + (.parameters // []))[] | (.name + ":" + (.in // "query"))] | join(" ")))' "$1" | sort; }
    inv "$TMP/base.json" > "$TMP/base.inv"; inv "$TMP/head.json" > "$TMP/head.inv"

    # 3a: NEW operationIds — must have reached the GENERATED layer.
    # (zz_generated_commands.go lowercases operationIds into identifiers —
    # repoRerunActionJob → reporerunactionjob — so match case-insensitively.)
    NEWIDS=$(comm -13 <(sed 's/.*→ \(.*\) |.*/\1/' "$TMP/base.inv" | sort -u) \
                       <(sed 's/.*→ \(.*\) |.*/\1/' "$TMP/head.inv" | sort -u) | grep -v '^-$' || true)
    for OP in $NEWIDS; do
      if [ -f "$GEN_COMMANDS" ] && grep -qiF "$OP" "$GEN_COMMANDS"; then
        ok "  diff: new op $OP → generated fj layer"
      else
        red "new operation '$OP' missing from the generated fj layer — SDK/CLI regen skipped?"
      fi
    done

    # 3b: NEW parameters on EXISTING (method,path) — claimed, or residue.
    UNCLAIMED="$TMP/unclaimed"; : > "$UNCLAIMED"
    while IFS= read -r LINE; do
      PKEY="${LINE%% → *}"                                   # "get /repos/{o}/{r}/x"
      OLD=$(grep -F "$PKEY → " "$TMP/base.inv" | head -1)
      [ -n "$OLD" ] || continue                              # new endpoint — covered by 3a
      NEWP=$(sed 's/.*| //' <<< "$LINE" | tr ' ' '\n' | grep -v '^$')
      OLDP=$(sed 's/.*| //' <<< "$OLD"  | tr ' ' '\n' | grep -v '^$')
      for PARAM in $NEWP; do
        grep -qxF "$PARAM" <<< "$OLDP" && continue
        PNAME="${PARAM%%:*}"
        OWNER=$(claim_for "${PKEY#* }" "$PNAME")
        if [ -n "$OWNER" ]; then
          echo "  ⚠️  new param '$PNAME' on $PKEY — claimed by $OWNER"
        else
          echo "  ⚠️  UNCLAIMED new param '$PNAME' on $PKEY — generative residue"
          echo "$PKEY|$PNAME|$(sed 's/.*→ \(.*\) |.*/\1/' <<< "$LINE")" >> "$UNCLAIMED"
        fi
      done
    done < "$TMP/head.inv"
    if [ -s "$UNCLAIMED" ]; then
      AMBER=$((AMBER + $(wc -l < "$UNCLAIMED")))
      mkdir -p "$(dirname "$TASKS_OUT")"
      jq -Rn --arg raw "$(cat "$UNCLAIMED")" '
        {generated_at: (now | todate),
         note: "implement each polished surface on the delta trunk (propagation carries it to every major), then graduate the params into features.yaml obligations",
         tasks: ($raw | split("\n") | map(select(length > 0))
           | map(split("|") | {endpoint: .[0], param: .[1], operation: .[2],
               ask: ("expose \u0027" + .[1] + "\u0027 on the polished fj command for " + .[0])}))}' \
        > "$TASKS_OUT"
      echo "::warning::unclaimed upstream parameters → $TASKS_OUT — implement the polished surface on the trunk, then graduate into feature obligations"
    fi
  fi
  rm -rf "$TMP"
fi

echo ""
echo "feature matrix: $GREEN checks green, $AMBER amber task(s)"
if [ "$RED" = 1 ]; then
  echo "::error::feature matrix RED — a declared obligation was lost; sync blocked"
  exit 1
fi
exit 0
