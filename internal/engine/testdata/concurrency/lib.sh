# Sourced by the probes. Builds berimbau from this worktree and gives each probe a fresh
# HOME, XDG dirs, config and git project under $TMPDIR. Nothing outside $TMPDIR is touched.
set -u
W=$(cd "$(dirname "$0")/.." && pwd)
export TMPDIR=${TMPDIR:-$(mktemp -d)}
if [ -n "${BB:-}" ]; then
  B=$BB # a binary already built, as scripts/verify gives
else
  B=$TMPDIR/b/berimbau
  (cd "$W" && go build -o "$B" ./cmd/berimbau) || exit 1
fi
T=$(mktemp -d "$TMPDIR/probe-XXXXXX")
export HOME=$T/home XDG_STATE_HOME=$T/state XDG_CONFIG_HOME=$T/cfg
export BERIMBAU_CONFIG=$XDG_CONFIG_HOME/berimbau/config.toml
mkdir -p "$HOME" "$XDG_STATE_HOME" "$XDG_CONFIG_HOME/berimbau"
printf 'identity = "local:tester"\nmachine = "box"\n' > "$BERIMBAU_CONFIG"
up() { cut -d" " -f1 /proc/uptime; }
project() { # project <dir>: an empty git project with .berimbau/
  mkdir -p "$1/.berimbau/agents" "$1/.berimbau/checks"; (cd "$1" && git init -q . && git config user.email t@t && git config user.name t && printf '.berimbau/runs/\n.berimbau/store/\n' > .gitignore)
}
script() { printf '#!/bin/sh\n%s\n' "$3" > "$1/.berimbau/$2"; chmod +x "$1/.berimbau/$2"; } # script <project> <path> <body>
activate() { (cd "$1" && git add -A && git commit -qm board && "$B" update --yes >/dev/null); }
P=$T/proj; project "$P"; cd "$P"
