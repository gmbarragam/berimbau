#!/usr/bin/env python3
"""The work of scripts/freeze-release: drive a built berimbau through the recipe in the README
it writes, scrub what changes between two runs, and write the compat folder.

usage: freeze-release.py <X.Y.Z> <binary> <cli.txt> <out dir>     (stdlib only)
"""
import json, os, re, shutil, subprocess, sys, tempfile, time

CONFIG = """identity = "github:verify"
machine = "verify"
consent = "card"
kill_grace = "5s"
inline_wait = "10s"
wip = 2
reserve_after = "10m"
auto_take = false

[store]
kind = "file"
root = ".berimbau/store"

[env]
"agent:builder" = ["TERM"]

[[notifier]]
name = "quiet"
argv = ["true"]
kinds = ["card_done"]
about = "all"
self = true
timeout = "5s"
env = ["TERM"]
"""

STUB = """#!/bin/sh
# runs no .md agent: the board has none
exit 0
"""

# The plan step, with every key a step takes: the compat board must exercise all of them.
PLAN_STEP = """[[step]]                         # the first step is where `berimbau add` puts a card
id = "plan"                      # a name: lowercase letters, digits, - and _
role = "plan"                    # plan | execution | validation; labels the step in reports
agents = [{ name = "planner", when = [{ check = "tests", params = { suite = "plan" } }], params = { depth = "short" }, isolated_home = true }]
enter = [{ check = "tests", params = { suite = "enter" } }]
exit = [{ check = "tests", params = { suite = "exit" } }]
gate = "human"
owner = "github:verify"
requires = ["git"]
max_attempts  = 2
max_resumes   = 1
timeout       = "20m"
check_timeout = "10m"
on_exhausted  = "failed"
weight        = 1
next = "build"                   # where the card goes when this step passes
"""

README = """# The frozen v{version} board and command line

The release pull request writes this folder: `scripts/freeze-release {version}` builds the
checkout being released and drives it through the steps below. Until `v{version}` is tagged, the
folder follows main. From the tag on, **never edit anything here**: these files are what
berimbau v{version} wrote, and every later engine must run them. A test that fails on them is a
change that breaks a person who upgrades: fix the change. A renamed command or flag gets a row in
`internal/cli/deprecation.go`.

## Source

The binary is built from the checkout the release pull request is made from:

```
go build -ldflags "-X berimbau/internal/engine.Version={version} -X berimbau/internal/engine.Commit=<short sha>" ./cmd/berimbau
```

No commit is named here: two runs of the script on one commit write the same bytes.

## What wrote it

In a throwaway HOME, XDG directories and `BERIMBAU_CONFIG` (`config.toml`, written first), in a new
repository holding `README.md`, driven by `scripts/freeze-release.py`:

1. `git init -q -b main`
2. `berimbau init --runner none --platform local --test true`
3. By hand, in `.berimbau/`: a stub `runners/stub`; in `board.toml`, `min_engine`, `runner`,
   `weight` in `[defaults]`, and every step key on `plan`, `gate = "human"` among them.
4. The commit below, then `berimbau update --yes`.
5. `add "a finished card"`, `tick` to its gate, `ok`, `tick` until done.
6. `add "a card at the plan gate"`, `tick` to its gate.
7. `add --no-take "a card nobody took"`.

`project/.berimbau/` is that tree without `runs/` and `store/`; `project/gitignore` is init's
`.gitignore`; `store/` is `.berimbau/store/`; `cli.txt` is v{version}'s commands, subcommands and
flags (`go run ./scripts/cli-surface`); `commit` is the commit `update` recorded.

The script scrubs what differs between two runs: every card, event, run and claim id becomes one
numbered in the order the events happened, every stamp is a fixed instant of that order, and
durations, process ids and the checkout id are zero. Each engine decision's `base` is computed again
from the new ids, and the script opens a copy of the folder and stops if a card does not fold
with no warning to where the steps left it.

## Using a copy

Copy `project/`, rename `gitignore` to `.gitignore`, keeping file modes; put `store/` at
`.berimbau/store/` and `config.toml` where `BERIMBAU_CONFIG` names it. Then commit:

```
GIT_AUTHOR_NAME="berimbau compat" GIT_AUTHOR_EMAIL=compat@example.invalid
GIT_AUTHOR_DATE="2026-01-01T00:00:00 +0000"
GIT_COMMITTER_NAME="berimbau compat" GIT_COMMITTER_EMAIL=compat@example.invalid
GIT_COMMITTER_DATE="2026-01-01T00:00:00 +0000"
git init -q -b main
git add .berimbau .gitignore README.md
git commit -q -m "frozen v{version} board"
```

The commit is the one in `commit`, the one `update` recorded, so no card is held for a changed
board.

## Keys left out

Of `board.Board` and `config.File`, only what needs ai-memory: `store.url`, `store.workspace`,
`store.project` and `store.key_file`.
"""

DATE = "2026-01-01T00:00:00 +0000"
ULID = re.compile(r"(?<![0-9a-z])01[0-9a-hjkmnp-tv-z]{24}(?![0-9a-z])")
STAMP = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)")
NUMBERS = re.compile(r'(\\"(?:ms|pid|pgid|duration_ms)\\":)\d+')
BOOT = re.compile(r'(\\"supervisor\\":\{\\"pid\\":\d+,\\"start\\":\\")[^\\]*')  # boot id and ticks since boot
BASE = re.compile(r'(\\"base\\":\\")([0-9a-f]{16})(\\")')  # a digest of event ids: recomputed for the new ids
EVENT = re.compile(r"```json berimbau-event/1\n(.*?)\n```", re.S)
# The kinds only a person writes: their ids make an engine decision's base (state.byPerson).
PEOPLE = {"approved", "rejected", "assigned", "moved", "stopped", "cancelled", "taken", "flow_version_set",
          "steered", "allowed"}
CHECKOUT = re.compile(r'(\\"checkout\\":\\")[0-9a-f]{16}(\\")')


def die(msg):
    sys.exit(f"freeze-release: {msg}")


def main(version, binary, surface, out):
    work = tempfile.mkdtemp(prefix="freeze-release.")
    try:
        build(version, os.path.abspath(binary), work)
        assemble(version, work, surface, out)
        check(os.path.abspath(binary), out, os.path.join(work, "check"))
    finally:
        shutil.rmtree(work, ignore_errors=True)


def build(version, binary, work):
    home = os.path.join(work, "home")
    os.makedirs(home)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("BERIMBAU_", "XDG_", "GIT_", "AI_MEMORY"))}
    env.update(HOME=home, XDG_CONFIG_HOME=home + "/.config", XDG_STATE_HOME=home + "/.local/state",
               XDG_DATA_HOME=home + "/.local/share", BERIMBAU_CONFIG=os.path.join(work, "config.toml"),
               TERM="dumb", GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
    for who in ("AUTHOR", "COMMITTER"):
        env[f"GIT_{who}_NAME"] = "berimbau compat"
        env[f"GIT_{who}_EMAIL"] = "compat@example.invalid"
        env[f"GIT_{who}_DATE"] = DATE
    with open(env["BERIMBAU_CONFIG"], "w") as f:
        f.write(CONFIG)
    repo = os.path.join(work, "project")
    os.makedirs(repo)

    def run(*args, check=True):
        p = subprocess.run(args, cwd=repo, env=env, capture_output=True, text=True)
        if check and p.returncode:
            die(f"{' '.join(args)}: exit {p.returncode}\n{p.stdout}{p.stderr}")
        return p.stdout

    bb = lambda *a: run(binary, *a)  # noqa: E731
    with open(os.path.join(repo, "README.md"), "w") as f:
        f.write(f"a project whose board berimbau v{version} wrote\n")
    run("git", "init", "-q", "-b", "main")
    bb("init", "--runner", "none", "--platform", "local", "--test", "true")

    d = os.path.join(repo, ".berimbau")
    os.makedirs(os.path.join(d, "runners"), exist_ok=True)
    with open(os.path.join(d, "runners", "stub"), "w") as f:
        f.write(STUB)
    os.chmod(os.path.join(d, "runners", "stub"), 0o755)
    path = os.path.join(d, "board.toml")
    text = open(path).read()
    text, n = re.subn(r'(?m)^(runner\s*=.*\n)?(?=workspace\s*=)', 'min_engine = "%s"\nrunner = "stub"\n' % version, text, count=1)
    if not n:
        die("init's board.toml has no workspace line to put min_engine and runner before")
    if "weight" not in text.split("[[step]]")[0]:
        text, n = re.subn(r'(?m)^(on_exhausted\s*=.*\n)', r'\1weight        = 1\n', text, count=1)
        if not n:
            die("init's board.toml has no [defaults] on_exhausted line")
    head, sep, rest = text.partition("[[step]]")
    first, sep2, tail = rest.partition("[[step]]")
    if not sep or not sep2:
        die("init's board.toml has no two steps")
    text = head + PLAN_STEP + "\n" + sep2 + tail
    with open(path, "w") as f:
        f.write(text)

    run("git", "add", ".berimbau", ".gitignore", "README.md")
    run("git", "commit", "-q", "-m", f"frozen v{version} board")
    commit = run("git", "rev-parse", "HEAD").strip()
    bb("update", "--yes")

    def card(id):
        return json.loads(bb("card", id, "--json"))

    def tick_to(id, status):
        for _ in range(300):
            if card(id)["status"] == status:
                return
            bb("tick")
            time.sleep(0.1)
        die(f"card {id} never {status}: {card(id)}")

    done = json.loads(bb("add", "a finished card", "--json"))["id"]
    tick_to(done, "awaiting_human")
    bb("ok", done)
    tick_to(done, "done")
    gated = json.loads(bb("add", "a card at the plan gate", "--json"))["id"]
    tick_to(gated, "awaiting_human")
    bb("add", "--no-take", "a card nobody took")
    with open(os.path.join(work, "commit"), "w") as f:
        f.write(commit + "\n")


def assemble(version, work, surface, out):
    repo = os.path.join(work, "project")
    if os.path.exists(out):
        shutil.rmtree(out)
    os.makedirs(out)
    ignore = lambda d, names: [n for n in names if os.path.basename(d) == ".berimbau" and n in ("runs", "store")]  # noqa: E731
    shutil.copytree(os.path.join(repo, ".berimbau"), os.path.join(out, "project", ".berimbau"), ignore=ignore)
    shutil.copytree(os.path.join(repo, ".berimbau", "store"), os.path.join(out, "store"))
    shutil.copy(os.path.join(repo, ".gitignore"), os.path.join(out, "project", "gitignore"))
    shutil.copy(os.path.join(repo, "README.md"), os.path.join(out, "project", "README.md"))
    shutil.copy(os.path.join(work, "config.toml"), os.path.join(out, "config.toml"))
    shutil.copy(os.path.join(work, "commit"), os.path.join(out, "commit"))
    shutil.copy(surface, os.path.join(out, "cli.txt"))
    with open(os.path.join(out, "README.md"), "w") as f:
        f.write(README.format(version=version))
    scrub(os.path.join(out, "store"))
    for root, _, files in os.walk(out):
        for name in files:
            p = os.path.join(root, name)
            os.chmod(p, 0o755 if os.stat(p).st_mode & 0o111 else 0o644)


def check(binary, out, work):
    """Opens a copy of the folder as its README says and dies unless every card folds with no
    warning to where the steps left it: the folder is what every later engine must run."""
    home, repo = os.path.join(work, "home"), os.path.join(work, "project")
    shutil.copytree(os.path.join(out, "project"), repo, symlinks=True)
    os.rename(os.path.join(repo, "gitignore"), os.path.join(repo, ".gitignore"))
    shutil.copytree(os.path.join(out, "store"), os.path.join(repo, ".berimbau", "store"))
    os.makedirs(home)
    env = {"HOME": home, "PATH": os.environ.get("PATH", "/usr/bin:/bin"), "TERM": "dumb",
           "BERIMBAU_CONFIG": os.path.join(out, "config.toml"), "XDG_CONFIG_HOME": home + "/.config",
           "XDG_STATE_HOME": home + "/.local/state", "XDG_DATA_HOME": home + "/.local/share",
           "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull}
    for who in ("AUTHOR", "COMMITTER"):
        env.update({f"GIT_{who}_NAME": "berimbau compat", f"GIT_{who}_EMAIL": "compat@example.invalid",
                    f"GIT_{who}_DATE": DATE})

    def run(*args):
        p = subprocess.run(args, cwd=repo, env=env, capture_output=True, text=True)
        if p.returncode or p.stderr:
            die(f"the frozen board: {' '.join(args[1:] if args[0] == binary else args)}: exit {p.returncode}\n{p.stderr}")
        return p.stdout

    run("git", "init", "-q", "-b", "main")
    run("git", "add", ".berimbau", ".gitignore", "README.md")
    run("git", "commit", "-q", "-m", "frozen board")
    want = {"a finished card": "done", "a card at the plan gate": "awaiting_human", "a card nobody took": "idle"}
    cards = json.loads(run(binary, "status", "--done", "--json"))["cards"]
    if sorted(c["title"] for c in cards) != sorted(want):
        die(f"the frozen board has cards {[c['title'] for c in cards]}, want {list(want)}")
    for c in cards:
        got = json.loads(run(binary, "card", c["id"], "--json"))
        if got["status"] != want[got["title"]] or got.get("warnings"):
            die(f"the frozen board folds {got['title']!r} to {got['status']}, want {want[got['title']]}: "
                f"{got.get('warnings')}")


def files_of(root):
    return sorted(os.path.join(d, n) for d, _, names in os.walk(root) for n in names)


def scrub(store):
    """Renames and rewrites the store so two runs write the same bytes."""
    files = files_of(store)
    ids = set()
    for p in files:
        ids.update(ULID.findall(os.path.relpath(p, store)))
        ids.update(ULID.findall(open(p, encoding="utf-8").read()))
    # A ULID sorts by the time it was made: the order of the ids is the order of the events.
    new = {old: "01%024d" % i for i, old in enumerate(sorted(ids))}
    sub = lambda s: ULID.sub(lambda m: new[m.group(0)], s)  # noqa: E731

    pages = {}
    for p in files:
        rel = os.path.relpath(p, store)
        text = open(p, encoding="utf-8").read()
        event = ULID.search(re.sub(r'^\{"id":"[^"]*",', "", text))
        pages[sub(rel)] = (text, event.group(0) if event else None)
    ranked = sorted(pages, key=lambda r: (sub(pages[r][1] or ""), r))
    rebased = bases(pages, new)
    shutil.rmtree(store)
    for n, rel in enumerate(ranked):
        text, _ = pages[rel]
        text = sub(text)
        text = re.sub(r'^\{"id":"[0-9A-Z]{26}"', '{"id":"%026d"' % n, text)
        when = "2026-01-01T%02d:%02d:%02d.000000000Z" % (n // 3600, n // 60 % 60, n % 60)
        text = STAMP.sub(when, text)
        text = NUMBERS.sub(r"\g<1>0", text)
        text = BOOT.sub(r"\g<1>boot:0", text)
        text = CHECKOUT.sub(r"\g<1>0000000000000000\g<2>", text)
        text = BASE.sub(lambda m: m.group(1) + rebased[rel] + m.group(3), text)
        dest = os.path.join(store, rel)
        os.makedirs(os.path.dirname(dest), exist_ok=True)
        with open(dest, "w", encoding="utf-8") as f:
            f.write(text)


def fnv(id):
    h = 14695981039346656037  # FNV-1a, as state.idHash
    for b in id.encode():
        h = ((h ^ b) * 1099511628211) & 0xFFFFFFFFFFFFFFFF
    return h


def bases(pages, new):
    """The base of each engine decision, for the new ids: the xor of the hashes of the ids of
    the person's events the card folded before it, as state.Card.Seen. A decision whose base
    is not the one its own ids give was stale when written: the frozen board must not hold one."""
    cards = {}
    for rel, (text, _) in pages.items():
        parts = rel.split(os.sep)
        found = EVENT.search(json.loads(text).get("body", ""))
        if "cards" in parts and found:
            event = json.loads(found.group(1))
            cards.setdefault(parts[parts.index("cards") + 1], []).append((event["id"], event, rel))
    out = {}
    for events in cards.values():
        seen_old = seen_new = 0
        for id, event, rel in sorted(events, key=lambda e: e[0]):
            if "base" in event:
                if event["base"] != "%016x" % seen_old:
                    die(f"event {id} was decided on base {event['base']}, the card was {seen_old:016x}")
                out[rel] = "%016x" % seen_new
            auto = event["kind"] == "taken" and (event.get("data") or {}).get("auto") is True
            if event["kind"] in PEOPLE and not auto:
                seen_old ^= fnv(id)
                seen_new ^= fnv(new[id])
    return out


if __name__ == "__main__":
    if len(sys.argv) != 5:
        sys.exit(__doc__)
    main(*sys.argv[1:])
