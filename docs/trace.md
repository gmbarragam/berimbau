# Trace: where berimbau's own time goes

An optional, local recorder. It is off unless `BERIMBAU_TRACE` names a directory:

    BERIMBAU_TRACE=/tmp/berimbau-trace berimbau status

Unset or empty, nothing is created and nothing changes.

Every berimbau process then writes one file, `<unix ns>-<pid>.jsonl`, in that directory
(created with mode 0700, the file 0600), one JSON object per line:

    {"name":"log.list","proc":"<unix ns>-<pid>","id":3,"parent":1,"start":120345,"dur":88210,"attrs":{"rows":212}}

`start` and `dur` are nanoseconds; `start` counts from the process's first span. `parent`
is the `id` of the span this one ran inside (0: none), so the lines form a tree under the
`command` span, except for the ticks of `tick --watch` and `serve`, which are roots (see
below). A line is written when its span ends.

## What is recorded

Names: `command`, `log.list`, `log.cards`, `fold`, and for the store `store.above.*` (the
calls the engine makes) and `store.below.*` (the calls the cache passes on to the backend),
each of `list`, `list_under`, `names`, `create`.

What a tick does:

- `tick`: one tick (also under `tick --watch` and `serve`, one per board); `poll`: an idle
  poll of `tick --watch --forever`; `sleep`: the wait between two passes.
- One `act.*` span per act of a tick, named for its action: `act.drop_job`,
  `act.close_orphan`, `act.adopt`, `act.lose_launch`, `act.finish`, `act.interrupt`,
  `act.backstop`, `act.run_check`, `act.prepare_workspace`, `act.release_workspace`,
  `act.wait_check`, `act.record_check`, `act.advance`, `act.done`, `act.land`, `act.park`,
  `act.launch`. Under them, `run.launch` (the claim to the supervisor start) and
  `run.settle` (settling a run: finish, orphan, interrupt).
- Locks, each as the wait for it and the time it is held: `lock.wait.project` and
  `lock.held.project`, the same for `machine`, `hook` (a card's `workspace.lock`) and
  `notify`. The kind of the lock is in the span's name; its path is never recorded. The
  held spans of the project lock overlap the acts of the tick.
- Processes: `git` (each call), `hook` (each workspace hook), `check` (the start of a
  check and the wait for it), `notify.process` (each notifier). Each carries `exit`, the
  exit code (-1 when the process did not run), where one is known.

Attributes, all integers: `pages` and `page_ns` (page reads above the cache and their
time, counted on the span they ran in, not one span each), `below_pages` and
`below_page_ns` (those that reached the backend), `rows`, `cards`, `events`, `exit`.

## Long processes

`tick --watch` and `serve` write one root `tick` span per tick (parent 0, not under the
`command` span, which has no end to wait for), and a root `sleep` span for each wait. The
file is flushed after every tick, so it can be read while the process runs, and a process
stopped by SIGTERM leaves only whole lines.

## Reading a trace

    scripts/trace-summary <dir>

reads every `*.jsonl` of the directory, joins the spans of one process across its files
by `proc` and `id`, and prints one row per name, longest total first:

    name  count  total  self  self%

`total` and `self` are in ms. `self` is a span's duration minus the union of its children's
intervals (locks held overlap acts, so it is not their sum). Under the table, one line per
root name (`command`, `tick`, `sleep`, ...): `unexplained: <name> <n>% of <total>`, the
share of the roots' time that no descendant covers. A last line cut off by a killed
process is skipped, with a note on stderr. Exit 2 when the directory is missing.

## What is never recorded

Paths, titles, card ids, arguments, the name of the command, prompts, transcripts and
output. A span takes a name and integer attributes from constants of the `spantrace`
package, and nothing else.

## Limits

- Files older than a day are removed when a process starts recording, and the oldest go
  while the directory holds more than 16 MiB. Only files with the trace name are touched.
- A file holds at most 5000 spans. At the cap the process closes it and opens the next,
  `<unix ns>-<pid>.jsonl` with a new time and the same pid; every line keeps the `proc`
  of the first file, and `id` and `start` go on counting, so one process is its files
  joined by `proc` and `id`. The directory cap above is checked at each new file too.
- A line is never split between two writes: a process killed leaves whole lines.
- A failure to open or write the file turns recording off for the rest of the process,
  silently; the command is not affected.
- The line format may change between versions.
