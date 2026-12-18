#!/bin/bash
# Finding 2: take on another checkout after ok at a human gate reruns the agent.
set -eu -o pipefail
BB=${BB:?built binary}
TMP=$(mktemp -d "${TMPDIR:-/tmp}/neon2.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
export HOME="$TMP/home" XDG_CONFIG_HOME="$TMP/home/.config" XDG_STATE_HOME="$TMP/home/.local/state"
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
unset BERIMBAU_CONTRACT BERIMBAU_CONFIG BERIMBAU_PROJECT BERIMBAU_CARD_ID BERIMBAU_STEP BERIMBAU_WORKSPACE BERIMBAU_RUN_DIR BERIMBAU_JOB_DIR
mkdir -p "$XDG_CONFIG_HOME/berimbau" "$TMP/repoA/.berimbau/agents"
for m in a b; do cat > "$TMP/cfg$m.toml" <<E2
identity = "github:ana"
machine = "m$m"
[store]
kind = "file"
root = "$TMP/store"
E2
done
cat > "$TMP/repoA/.berimbau/board.toml" <<'E2'
[[step]]
id = "plan"
agents = [{ name = "ok" }]
gate = "human"
E2
cat > "$TMP/repoA/.berimbau/agents/ok" <<E2
#!/bin/sh
echo "\$BERIMBAU_RUN_DIR" >> "$TMP/runs.log"
E2
chmod +x "$TMP/repoA/.berimbau/agents/ok"
printf ".berimbau/runs/\n.berimbau/store/\n" > "$TMP/repoA/.gitignore"
git -C "$TMP/repoA" init -q -b main
git -C "$TMP/repoA" add .berimbau .gitignore
git -C "$TMP/repoA" -c commit.gpgsign=false commit -q -m "board"
git clone -q "$TMP/repoA" "$TMP/repoB"
A() { (cd "$TMP/repoA" && BERIMBAU_CONFIG="$TMP/cfga.toml" "$BB" "$@"); }
B() { (cd "$TMP/repoB" && BERIMBAU_CONFIG="$TMP/cfgb.toml" "$BB" "$@"); }
st() { "$1" card "$2" --json | python3 -c "import json,sys; print(json.load(sys.stdin)['status'])"; }
tick_until() { # side card want
  for _ in $(seq 1 200); do
    [ "$(st "$1" "$2")" = "$3" ] && return 0
    "$1" tick >/dev/null; sleep 0.05
  done
  echo "timed out waiting for $3 (now $(st "$1" "$2"))" >&2; return 1
}
A update --yes >/dev/null
CARD=$(A add "gated work" --json | python3 -c "import json,sys; print(json.load(sys.stdin)['id'])")
tick_until A "$CARD" awaiting_human
echo "runs before ok: $(wc -l < "$TMP/runs.log")"
A ok "$CARD" >/dev/null
B take "$CARD" >/dev/null
tick_until B "$CARD" done || true
echo "runs after take+tick on B: $(wc -l < "$TMP/runs.log")"
B card "$CARD" --json | python3 -c "
import json, sys
c = json.load(sys.stdin)
print('status:', c['status'])
print('approvals:', len(c.get('approvals') or []))
print('events:', [e['kind'] for e in c['events']])
"
