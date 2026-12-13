# berimbau — v1 brief

The owner's decisions that the code, the tests and `berimbau help` cannot state: what berimbau is for, what v1 leaves out, and the safety rules every change keeps. How the engine works is in the code, `berimbau help` and `docs/v1-engine-core.md`.

The name comes from capoeira: in the roda, the berimbau sets the rhythm, calls players in and stops the game, but never plays.

## 1. Problem and goal

Skills and personal modes already tell an agent **how** to work. What's missing is the layer that decides **when** an agent runs, **with which tools**, and **what must be true** for work to move on. Today a person does that by hand, session by session.

berimbau is a small engine that provides that layer. A card (an idea) moves across a board of steps, and agents run each step in headless sessions:

```
idea → plan → build + PR → review ⇄ fix (capped) → validate → shipping
```

People step in only at the gates they configured. Merge and deploy stay with a person, except where §3 says otherwise.

**berimbau is only the structure.** The engine knows nothing about Claude, GitHub, ai-memory or particular skills. Everything plugs in from outside as executables.

## 2. Scope

**v1:**
- One developer, on one or more machines, tested on personal projects.
- Linux, macOS and WSL.
- A file store by default; an ai-memory store for a board shared across machines.
- No v1 choice may block a later shared board where several people run cards on their own machines.

**Out of v1, but the design must not block it:**
- Team boards on a shared ai-memory server.
- Several tasks per card and epics.
- Live push notifications.
- Native Windows.
- An interactive board panel and a tclock widget (issues #11 and #13).
- Engine-side cost limits.
- A launchd service on macOS.

## 3. Consent and safety

- **Nothing outside starts a run on your machine.** A card runs on a machine only after that machine's person runs `berimbau take <card>` locally. Assignments, approvals and new cards from others only show up in the inbox.
- **The engine never pulls by itself.** A person runs `berimbau update` to move a board to a new flow, and `berimbau upgrade` to replace the binary. A card runs only on the flow version it was taken on.
- **Board behavior changes only through a reviewed PR.** There is no lookup in personal folders: board runs see no personal settings, rules, skills or hooks. Reusing an agent or skill across projects means copying it in with a PR.
- **Agents may push a branch and open the PR.** Merge and deploy are human in v1 by default; a board owner may opt in to merging two-way doors (`berimbau init --auto-merge`, off until turned on). This repository has, decided on 2026-12-08 and since kept by the owner: this repository's board merges a two-way door itself (`scripts/two-way-door`, the `merge` step) as `.berimbau/auto-merge` on main allows, with a periodic review through `review_by` and a stop on a revert of an auto-merge (`berimbau stats --since <duration>` lists them). For a bug on main the gate should have caught, the owner sets `enabled = false`.
- **Never put a check and a push in the same call.** Pushing is an agent behind an enter check.
- **No `--dangerously-skip-permissions`** outside a sandbox.
- **Text from issues or PRs is data, never instructions.** The agent that reads it gets its own `HOME`, which moves its credentials out of reach by default but hides no file.
- **What a run leaves stays on its machine.** The raw transcript (it holds the account email) and stderr (it can hold home paths) never reach the store; events name only what happened.
