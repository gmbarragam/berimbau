# Sharing one board between several people

A report, not an invariant and not a user guide. It records what the binary did on 2026-12-16 in throwaway worlds
with several people, each with their own `HOME`, config, state directory, key and checkout. Nothing was fixed here.

Repeat it:

```
go test -count=1 -v ./scripts -run 'TestVerifyScenarios/shared-board$' -args -verify       # needs ai-memory
go test -count=1 -v ./scripts -run 'TestVerifyScenarios/shared-board-branches' -args -verify
```

The first takes about four minutes, most of it the two boards of the load step; the second a few seconds.

Both scenarios pass while the behaviour is as written here, and print `breaks: R<n>` at each break. The card that
fixes a break flips the assertion beside that line. The agents are shell scripts; no real Claude, `gh` or owner
config is used. The agent of `shared-board-branches` copies the shipped builder's branch name (R2) and its lack of
a push (R4): the scenario fails if the shipped `builder.md` changes either, and the script is then updated by hand.
An R4 fix made as an exit check also needs the scenario's `board.toml` updated by hand. Both scenarios set
`remote=yes` in the hook, as `init` renders it for a repository with a GitHub `origin`. All runs were on one host, over loopback, without TLS.

## Verdict

**The store can be shared today. The work cannot.** One ai-memory project gives every person the same cards, one
run per claim and a key per author, and nothing was lost from the log in any run. But a card's commits stay in the
clone that made them, so handing a card to another person loses them from that person's branch (R1, R3, R4), and
two cards can share a branch name (R2). Use a shared board only with one person per card from start to finish,
with the branch pushed by its agent. A second person also has to edit `boards.toml` by hand (R7).

## What works today

- Every person sees every card. An unknown id is refused and writes nothing.
- One run per card. Three races of `take` and `tick` from two machines gave one run each; so did six cards under
  two concurrent `serve --once` loops with `auto_take`.
- `auto_take` takes only a person's own cards: the other person's machine never ran them.
- A running card cannot be taken from another machine; the refusal names that machine.
- One identity on two checkouts with `auto_take`: one run per card, and consent did not move back and forth.
- A killed `serve` leaves its run alive. The other machine does not touch it; the owner's next tick collects it once.
- A store outage during a run stops the tick (`store: unreachable`) and loses nothing.
- Two cards added at once with one title are two cards with two ids.
- A run in flight when another person publishes a new flow is still collected.
- The root token is refused, so no page is written without an author.
- No per-card file is tracked in git.

## What breaks

Ordered by risk: lost work, wrong agent or double spend, board stops, cost, friction. Effort: S is under a day,
M a few days.

| id | question | observed | repro (scenario, step) | risk | smallest change (files) | effort |
|---|---|---|---|---|---|---|
| R1 | Can another person take the next step? | B's branch starts from `main`; A's unpushed commit is not in it. The card still reaches `done`. | `shared-board-branches`, `unpushed-handoff` | lost work | record the branch tip when a run ends and refuse, or warn, on `take` where the commit is missing (`internal/engine/take.go`, `internal/state`) | M |
| R2 | Do branch names collide? | The shipped builder uses `card/<id8>`. Two cards added within about a second share it: the second one's commits go on top of the first's branch. | `shared-board-branches`, `branch-names` | lost work (mixed work) | use the full id (`internal/cli/initfiles/shared/claude/agents/builder.md`, the `init` messages, `internal/lessons`) | S |
| R3 | Does a pushed branch hand over? | The workspace hook never fetches the card's branch: with `remote=yes` it fetches only the base branch, with `remote=no` (local platform) nothing. B who has not fetched builds from `main`, and B's push is rejected. After `git fetch` by hand, B's branch holds A's commit. | `shared-board-branches`, `pushed-handoff` (`remote=yes`) | lost work | in `prepare`, whenever there is an `origin`, fetch the base branch and the card's branch, under either rendering (`internal/cli/initfiles/shared/all/workspace`, `internal/cli/init.go`, `.berimbau/workspace`) | S |
| R4 | Where is a finished card's work? | A card is `done` while its commits exist only on the machine that ran it. | `shared-board-branches`, `merge` | lost work | push in the builder, or an exit check that the branch is on `origin` (init's local template) | S |
| R5 | Who may take a card? | B takes a card A has consented to, while it is idle, with no warning. The only warning is about gates, when the card has an owner. | `shared-board`, `take-across` | wrong agent or double spend | note, or refuse without a flag, when consent is another person's (`internal/engine/take.go`) | S |
| R6 | What does one person's `update` do to the others? | Every card on a checkout that has not pulled is held `flow_outdated` until that person runs `update`. `serve` never pulls. | `shared-board`, `flow-versions` | board stops | show it louder (`inbox`, service status); an opt-in fast-forward would change the rule that only a person's `update` moves the board (the `engine` package, update) | S to M |
| R7 | Can a second person run the board? | A fresh clone is not registered. `init` refuses it and no other command registers, so `serve` and the service do nothing there. | `shared-board`, `join` | board stops | register on `update`, or add `boards add` (`internal/cli/boards.go`, `internal/cli/cli.go`) | S |
| R8 | What if a person pulls with `git`? | `update` then says `flow up to date` and re-pins nothing: each card is held `flow_changed` until `take`. The `flow_outdated` hint itself suggests "merge in" a branch. | `shared-board`, `flow-versions` | board stops | let `update` re-pin this checkout's consents when already up to date (`internal/engine`, update) | S |
| R9 | Is `wip` shared? | No. With `wip = 1` on each, two machines run two cards at once. N people give N times `wip`; the reservation is per checkout too. | `shared-board`, `wip` | cost | document it; a board-wide cap needs counting from the log (M) | S (docs) |
| R10 | Does `pause` stop the board? | No. A's `boards pause` stops A only; B launches. | `shared-board`, `wip` | cost | say so in `pause`'s output and help (`internal/cli`) | S |
| R11 | What does it cost? | Each idle tick of each machine downloads the whole page list. Bytes grow with every page ever written. | `shared-board`, `load` | cost | the tick read optimization (`internal/store`) | M |
| R12 | How fast does a machine see another's write? | `wake` is a local file: A's `add` does not wake B's `serve`, which waits for its interval (default 15s). | `shared-board`, `wake` | friction | none proposed; document it | S |

## 1. Cards, claims, the lock, wip and flow versions

- **Visibility.** B sees A's card with `hold: needs_take`.
- **Claims.** Both machines cannot run one card. Consent is one per card: the later `take` moves it. The create-only
  claim page decides between ticks that do race.
- **The project lock** (`.berimbau/runs/.lock`) is a `flock` in one checkout. It protects that checkout's ticks and
  commands and nothing across machines. A tick does not hold it (nor the machine lock) while a check wait or a workspace
  hook runs; a card's `runs/<card>/workspace.lock` keeps two hook runs for it from overlapping. This was read from the code (`internal/engine/lock.go`);
  the races above are consistent with it.
- **`wip`, reservation, pause** are per machine or checkout.
- **Flow versions.** The active flow is board-wide.

```
[shared-board] breaks: R5 bob takes a card ana consented to while it is idle, with no warning
[ana] $ berimbau take <card>
berimbau take: card <card> is running in checkout <id> on bob-pc: stop it there first
[shared-board] 3 races of take and tick on two machines: one run each
[shared-board] two serve loops, 6 cards: each ran once, on its creator's machine
[shared-board] breaks: R9 wip = 1 and two machines run two cards at once
[ana] $ berimbau boards pause .
paused checkout
[bob] $ berimbau tick
<card>  launch ok (attempt 1)

[ana] $ berimbau update --yes          (a one-line change to board.toml, pushed)
flow 360e2784cf63 is active
card <card> stays on its flow: taken by github:bob on bob-pc in another checkout: ...
[bob] $ berimbau card <card>
hold: flow_outdated: flow outdated: this checkout's `.berimbau/` is 5f451eecf0b3, the board runs 360e2784cf63: ...
[bob] $ berimbau update --yes          (not fetched before)
pulled flow 360e2784cf63, the active one
card <card> continues on flow 360e2784cf63
                                       (next flow version, B runs `git pull` first)
[bob] $ berimbau update --yes
flow up to date (c527d62b8a0c)
[bob] $ berimbau card <card>
hold: flow_changed: card is on flow 360e2784cf63, the board is on c527d62b8a0c: `berimbau take <card>` ...
```

The lead expected an unfetched `update` on a machine that is behind to be refused. It is not: it fast-forwards,
publishes nothing new, re-pins that checkout's cards, and the board stays on the newer flow. A diverged checkout
was not tried. While the card is held, a run that ends is recorded and the card waits; it moves on after the
`update`.

## 2. Branches, worktrees and merging

Each person's workspace hook makes worktrees under their own `$HOME`, so worktrees never collide. Branch names do
(R2).

What the hook fetches depends on how `init` rendered it. With `remote=yes` (GitHub platform) it fetches only the
base branch. With `remote=no` (local platform, which `init` picks when there is no `origin` yet) it fetches nothing
and starts from the local `main`, even if an `origin` is added later: a second person's `main` is then never
refreshed by berimbau. That second part was read from the hook, not run.

The shipped templates say `card/<id8>`; this repository's own builder says `card/{{card_id}}`, which the
runner fills with the full id, so this board is not affected by R2.

Anyone who can push to `origin` can merge a card's branch: B merged A's and pushed `main` with plain git. berimbau
does not know about it; the card was already `done`. With no push of the branch there is nothing to merge.

```
[shared-board-branches] push=False fetch=False: bob's card/<id8> holds ['polish by bob']; card status done
[shared-board-branches] breaks: R1 ...
[shared-board-branches] push=True fetch=False: bob's card/<id8> holds ['polish by bob']; card status done
 ! [rejected]        card/<id8> -> card/<id8> (fetch first)
[shared-board-branches] push=True fetch=True: bob's card/<id8> holds ['polish by bob', 'build by ana']
[shared-board-branches] cards <a> and <b> both use card/<id8>
[shared-board-branches] bob's card/<id8> holds ['polish by bob', 'build by bob', 'polish by ana', 'build by ana']
[bob] $ git rev-parse --verify origin/card/<id8>
fatal: Needed a single revision
[shared-board-branches] breaks: R4 a card is done while its commits are only on the machine that ran it
```

Merge rights, branch protection and real pull requests on GitHub were **not run**: they need a real repository and
`gh`. On the `github` platform, who may merge is GitHub's branch protection, not berimbau's.

## 3. Git traffic

Cards add no commit under `.berimbau/`, however many run: after all the cards of `shared-board-branches`, the only
one is the board's own.

```
[ana] $ git log --all --since=2020-01-01 --until=2099-01-01 --format=%s -- .berimbau
add berimbau board
[ana] $ git ls-files .berimbau .gitignore
.berimbau/agents/... .berimbau/board.toml .berimbau/checks/... .berimbau/workspace .gitignore
[ana] $ cat .gitignore
.berimbau/runs/
.berimbau/store/
```

Card branches carry only what their agents commit. In `shared-board-branches` that is one commit per step, set by
the scenario's script. In this repository, the ten most recent card pull requests merged in the week below held 19
non-merge commits between them, from 1 to 5 each (`git rev-list --count --no-merges M^1..M^2` per merge `M`). This
is a sample: that week had 88 such merges, and the others were not counted.

This repository, `origin/main`, `git log --since=2026-12-07T00:00:00Z --until=2026-12-14T00:00:00Z -- .berimbau`:
33 commits, 28 of them not merges. The card's figure of 39 in those 7 days was **not reproduced** with these
dates. All of them change the flow (nothing else lives under `.berimbau/`), so each one that reaches `update` is a
new flow version for every person (R6). All 28 were authored under one git identity, the owner's, which the
board's agents also commit under. With several people, whoever can merge to `main` changes everyone's flow once
someone runs `update`.

## 4. Joining

Steps that worked:

1. On the server, as root: `POST /admin/human-users {"username": "<github login>"}`, then
   `POST /admin/api-credentials {"username": ..., "label": ...}`. The token returned is the person's `aim_` key.
2. The key in a file only that person reads.
3. `config.toml`: `identity = "github:<login>"`, `machine`, `[store] kind = "ai-memory"`, `url`, `key_file`,
   `project`.
4. Clone the repository, then `berimbau update --yes`.
5. **By hand** (R7): add `[[board]]` with `path = "<checkout>"` to `boards.toml`, next to `config.toml`.

There is no `berimbau doctor` command.

```
[cid] $ berimbau status                (no identity, and a `gh` that fails)
identity is not set: add identity = "github:<login>"
[cid] $ berimbau status                (empty key file, and the root token: the same message)
aimemory: key in <tmp>/cid.key is not a personal aim_ key; the root token writes pages with no author
[cid] $ berimbau status                (correct key)
checkout · 4 queued · 21 done (wip 0/1)
[cid] $ berimbau update --yes
flow up to date (c527d62b8a0c)
[cid] $ berimbau boards
no boards registered (berimbau init registers one)
[cid] $ berimbau serve --once
berimbau serve: no boards registered (berimbau init registers one)
[cid] $ berimbau init --runner none
berimbau init: <tmp>/cid/checkout already has a .berimbau/: init never overwrites a board
```

A missing key file (as opposed to an empty one) was not run. The message for an empty file does not say it is
empty.

**Not explained:** in one run on 2026-12-17, `cid`'s first `status` with the correct key gave no output and was
stopped after 60s. The next full run, and the earlier one behind this transcript, answered. The cause was not
found, so it is not listed as a break. If it repeats, it shows as a timeout at the `join` step.

**A server another machine reaches** was not run. It needs ai-memory bound beyond loopback and, since `url` accepts
`http://host:port` for any host, TLS in front of it (`https://`) or a private network: with plain HTTP the keys
cross the network in clear. Spell the URL the same way on a machine for its whole life: another spelling starts an
empty page cache that has witnessed nothing (`store.Cached`).

## 5. Load

Requests and bytes counted by a loopback proxy. The boards hold cards that were only created, so 200 cards are
about 200 pages. Per hour is at the default 15s interval. Times are one run on one host and only indicate size.

| board | serves | idle warm tick: requests, KiB, time | per hour |
|---|---|---|---|
| 10 cards | 1 | 1, 2.5, 0.02s | 240 requests, 0.6 MiB |
| 10 cards | 2 | 2, 5.0, 0.05s | 480, 1.2 MiB |
| 10 cards | 3 | 3, 7.5, 0.07s | 720, 1.8 MiB |
| 200 cards | 1 | 1, 45.9, 0.03s | 240, 10.8 MiB |
| 200 cards | 2 | 2, 91.8, 0.06s | 480, 21.5 MiB |
| 200 cards | 3 | 3, 137.7, 0.10s | 720, 32.3 MiB |

| board | cold tick (no page cache) | one busy tick (a launch) | each other machine's next tick |
|---|---|---|---|
| 10 cards | 12 requests, 16.7 KiB | 15 requests, 4 writes, 36.3 KiB | 6 requests, 10.7 KiB |
| 200 cards | 202 requests, 306.6 KiB | 15 requests, 4 writes, 340.1 KiB | 6 requests, 54.1 KiB |

A busy hour was **not measured**: it depends on how many runs start and end. Only the launching tick was counted.
To estimate one with N serves, start from the idle hour and add, per launch, the busy tick minus one idle tick on
the launching machine and the next tick minus one idle tick on each of the N - 1 others. At 10 cards that is 14
requests and 33.8 KiB, plus 5 requests and 8.2 KiB per other machine. The tick that collects the run is not in
this sum.

- The list is one `GET pages`, not paged, and it was complete at 200 cards.
- An idle warm tick is one request whatever the size, and about 235 bytes per page. A real card writes several
  pages, and done cards stay listed. **An estimate, not run:** 200 cards of 8 pages each would be about 370 KiB a
  tick, or 85 MiB an hour for each serve.
- The cache does its part: requests do not grow with the board once warm. What the tick read optimization can
  still save is the list itself, and the repeated lists of a busy tick.

### The closed-card file

`status`, `inbox`, `tick`, `serve` and the other readers of the folded state alone do not read a finished card's
pages again. Beside the page cache, `.berimbau/runs/cache/<store ID>/closed.json` keeps the fold of each closed card.
It is local and derived: never written to the shared store, safe to delete (the next read is a full read and writes it
again), and ignored, then rewritten, when it is unreadable or was written by another build. The fold's version is
the identity of the running binary (its path, size and mtime) with the file's format number: the fold is part of the
binary, so no change to it can leave a stale fold, and every build or upgrade costs one full read.

An entry is written when the card is closed, has no skipped page and no tampered record, and the store can vouch for
it. It is used only when the store's check of the card is the one written with it; otherwise the card is read.

- File store: the size and mtime of the card's own directory, of its `events/` and `claims/` directories, of every
  page directory under them and of each page's `v000001.json`; two stats a page instead of a read and a decode. A
  directory catches a version added or a page that comes or goes, the file an edit in place. Nothing is vouched for
  while any of them is younger than 2 s (the stamp's slack). The check is made from the page paths the entry holds,
  so a warm read makes no full `List`: the card ids come from the names under `cards/`, the board's own pages from
  `board/`, and only a card with no matching entry (an open card, a changed one, or all of them on a first read,
  when one `List` is cheaper than a listing each) is listed and read. A page deleted from the store under a closed
  card fails the check, and the card is read from the page cache as before. A process whose `Memo` has a stamp that
  still vouches for its rows (`serve`) keeps the full `List`, which then costs nothing.
- ai-memory: the path and `UpdatedAt` of every row of the card in the one `List` already made. No request.
- Any other store has no check: every card is read.

Stats, lessons, notify, report and `card` need records, so they read in full.

## Two checkouts, one card

An engine decision (a claim, `step_entered`, `card_done`, a park) lands only on the card as it was read. The
engine writes, in `base`, a digest of the ids of the person's events it had folded (stop, cancel, move,
take, ok, reject, assign, steer; the engine's own events and auto takes are left out, because the slot
rule already settles two engines and a late engine event must not undo a decision already carried out).
When the fold reaches such a decision and the person's events before it are others, it ignores the
decision with the warning `decided on <base>, the card changed (now <base>)`. A person's event never
carries a base and is never refused whatever the engine read. An event with no `base` (everything
written by v0.2.0) folds as before.

- A claim the fold ignored uses up its slot (`Card.Burned`: the next claim names the slot after it), since its page exists.
- The supervisor's process is not left untracked: a tick that finds a run directory of its checkout with a live supervisor whose run is not open kills it through its cgroup (`supervise.Signal`), and writes no `run_ended` the fold would refuse. The supervisor itself does not read the store, so the claim is not checked before the agent starts; the next tick closes that window.
- `take` of a stopped card whose stopped run belongs to another checkout is allowed (that checkout may be gone), and `take` after `ok` keeps the approval: the card's exit checks run in the checkout that holds it, and the agent is not run again.
- An engine older than this change reads the event, ignores `base` (`encoding/json` does not reject unknown fields in `page.Decode`) and applies the decision as it did: no worse than before, but its fold differs from a newer engine's on a card where the two collide. This change does not raise `min_engine`: the divergence is bounded to the race it closes, and a board that wants every checkout to agree raises `min_engine` with the usual `flow_version_set`.

## The leads

| lead | verdict | evidence |
|---|---|---|
| L1 lost work on handoff | confirmed | R1, R3 |
| L2 an idle card can be taken | confirmed; a running one cannot | R5, `take-across` |
| L3 the lock is local, the claim page arbitrates | confirmed: one run per card across machines. The lock itself was read, not tested | `claim-race`, `two-serves` |
| L4 wip and pause are per machine | confirmed for both. The reservation was not tested | R9, R10 |
| L5 a flow change holds other checkouts | partly refuted: `flow_outdated` confirmed (R6), but a person's own `update` pulls and re-pins their cards; `flow_changed` stays only after a `git pull` (R8) | `flow-versions` |
| L6 `wake` is local | confirmed: the other machine's wake file is untouched. The delay itself was not timed | R12 |
| L7 a tick lists the whole project | confirmed, one unpaged request, no truncation at 200 cards | R11, `load` |
| L8 branch names | confirmed for `card/<id8>`; the full `{{card_id}}` does not collide | R2 |
| L9 one identity, two checkouts | refuted: one run per card, consent stayed | `same-identity` |

**Forgery witness** (a page deleted and recreated with a person's key, read by a machine that never saw the
original): **not tested**, it needs an ai-memory delete the scenarios do not make. A page cache detects a rewrite only of pages it has seen
(`store.Cached`), so such a machine cannot tell. On a shared board this means any key holder can rewrite history for a newly
joined machine.

## Prototypes

No code prototype was built. Two choices were settled by experiment in the throwaway world:

- R3: running `git fetch origin` before the other person's tick is enough for the builder's `git switch` to pick up
  the pushed branch. So the fix can be a fetch in the hook, with no change to the agent's commands.
- R8: `update` alone (no pull first) both moves the checkout and re-pins. So the advice until a fix is: never pull
  by hand, run `berimbau update`.

## For the owner

These are recommendations; the decisions are yours.

1. **Are multi-person boards a goal for the first external release?** Recommendation: not as a promise. Ship it as
   "one person per card", after R7 and R2, which are small. Handing a card between people needs R1, R3 and R4.
2. **Which store should a team use?** Recommendation: ai-memory. Each write carries its key's user, and the root
   token is refused. A file store on a shared `root` works on one host (`two-people`,
   `shared-board-branches`), but nothing there proves who wrote a page, and it was not tried on a network
   filesystem.
3. **Who may merge on a shared board?** Recommendation: the card's effective owner or a second person through
   branch protection, and only people trusted to change the flow for changes under `.berimbau/`, since a merged
   change there runs on every machine after `update`. berimbau enforces none of this.
