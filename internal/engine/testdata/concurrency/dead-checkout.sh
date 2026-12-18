#!/bin/sh
# A card runs in a second checkout, which then disappears (its two processes are killed by
# pid and the directory removed). The first checkout tries to take the card over.
. "$(dirname "$0")/lib.sh"
printf '[store]\nroot = "%s"\n' "$T/store" >> "$BERIMBAU_CONFIG"
printf '[[step]]\nid = "work"\nagents = [{ name = "a" }]\n' > .berimbau/board.toml
script "$P" agents/a 'exec sleep 28.77'
activate "$P"
C=$T/clone; git clone -q "$P" "$C"; cd "$C"
"$B" add "card run from the clone" >/dev/null; "$B" tick; sleep 0.3
for f in .berimbau/runs/*/*/proc.json; do python3 -c '
import json,sys,os,signal
p=json.load(open(sys.argv[1])); os.kill(p["supervisor"]["pid"],signal.SIGKILL); os.kill(p["agent"]["pid"],signal.SIGKILL)' "$f"; done
cd "$P"; /bin/rm -rf "$C"
echo "--- take";  "$B" take 01; echo "rc=$?"
echo "--- stop";  "$B" stop 01 "that checkout is gone"; echo "rc=$?"
echo "--- take";  "$B" take 01; echo "rc=$?"
echo "--- tick";  "$B" tick; echo "rc=$?"
echo "--- take";  "$B" take 01; echo "rc=$?"
"$B" status
