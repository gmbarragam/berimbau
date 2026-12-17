# Traces: where a board's time and machine go

`berimbau-otel` is a separate program that sends each card as an OpenTelemetry trace to a
viewer on your machine. berimbau runs it as a `[[notifier]]`. Without the config lines
below nothing is sent. It is not in the releases and `berimbau upgrade` does not install it.

## Install

From a checkout of berimbau:

    go build -o ~/.local/bin/berimbau-otel ./cmd/berimbau-otel

Add to config.toml:

    [[notifier]]
    name = "otel"
    argv = ["berimbau-otel", "notify"]
    about = "all"
    self = true
    kinds = ["claimed", "run_ended", "check_result", "step_entered", "moved", "rejected", "parked", "interrupted", "card_done", "cancelled"]

Add `env = ["BERIMBAU_CONFIG"]` if you set it.

A notifier's first pass delivers nothing and a failed delivery is not retried. `replay`
posts every closed span of the board in `BERIMBAU_PROJECT`, or the current directory, and
writes nothing:

    berimbau-otel replay
    berimbau-otel replay --card <id>

`--endpoint` is `http://127.0.0.1:4318` by default. Only this machine is accepted
(`127.0.0.1`, `::1`, `localhost`), and a redirect is not followed.

## Sending elsewhere

Off unless `--remote URL` is given to `notify` or `replay`. There is no default URL. The
spans still go to `--endpoint`, and a second payload goes to `URL` (`/v1/traces`), built
from this allowlist (`internal/otel/remote.go`) and nothing else:

- span times, hashed trace, span and parent ids;
- `berimbau.span.kind` (also the span's name) and `berimbau.event.kind`;
- `berimbau.outcome`, `cicd.pipeline.task.run.result`, `cicd.pipeline.result`, each only
  when its value is one of berimbau's own words;
- `berimbau.attempt`, and the `berimbau.run.cpu.*`, `.memory.*`, `.io.*` and
  `berimbau.machine.load1_*` numbers.

No card title or text, path, host, board, step, check or agent name.

## Viewer

Any collector or viewer that takes OTLP/HTTP **JSON** on port 4318. One to try is Jaeger:

    docker run --rm -p 127.0.0.1:16686:16686 -p 127.0.0.1:4318:4318 jaegertracing/all-in-one

**Not measured or tried yet:** its memory and CPU, idle and loaded; that it takes this
exporter's JSON; how it shows a span whose parent has not arrived (an open visit or card).

## What a replay of this repository's board answered

Read on 2026-12-17: 162 cards, 3978 spans, 972 runs, none with resource numbers (they ran
before the recording existed). One card (`01ma1757bvqre7c63byaanxfv0`) was compared with
`berimbau report`: the same steps, run and check outcomes, and durations within 1 s. The
trace also has a `ci-green` and `pr-synced` pair in the `merge` visit that the report does
not list.

| question | from the traces | proved |
|---|---|---|
| can wip be raised | durations only, no load | no |
| did #66 and #68 lower the load | no load on those runs | no |
| why did the agy card's build time out | card `01m9nscjn06rb9vcx8devk07nt`: one `run build` ended `timeout` after 1095 s under a 1200 s limit | that it timed out; not why, which needs the calls inside the run |

Hand readings of load found by a search of the session transcripts, not tied to these cards
or pull requests: about 10, and up to 700 on 12 cores during a mutation run, when the board's
cards timed out. The traces of those runs hold no load to set beside them, and no hand
measurement of the #66, #68 or agy questions was found.

## Spans

One card is one trace: `trace_id` is the first 16 bytes of sha256(card id), `span_id` the
first 8 of sha256(span kind, the id of the event that opens or records it, check index).

| span | parent | start, end | posted on | question |
|---|---|---|---|---|
| card | none | created to done or cancelled | the closing event | where did the time go |
| step visit | card | the event that opens it (`card_created`, `step_entered`, `moved`, `rejected`) to the next one or the card's end | the closing event | which step takes the time |
| run | visit | `run_ended` started_at to ended_at | `run_ended` | where CPU goes, why it timed out |
| check | visit | ended_at of the kept exit record (else the event's time) less its duration | `check_result`, `claimed`, a landing `card_done` | did a change lower the load |
| parked, interrupted | visit | zero length | that event | why is the card stuck |

An open visit or card has no span yet. A card done and then moved again gets its card span
again, under the same id, with the later end.

## Attributes

The questions come from a search of the session transcripts of 2026-12-07 to 2026-12-14
for the owner's questions and for load and timeouts. It was not a full reading: the release
decision log, the CI failures of PRs #56 to #71, the card events, the `exit.json` files and
the load samples were not mined. A value that is not known has no attribute.

| attribute | question |
|---|---|
| `cicd.pipeline.name` (the project directory's name) | which board |
| `cicd.pipeline.run.id` (card id) | which card |
| `cicd.pipeline.task.name` (step or check) | which step or check takes the time |
| `cicd.pipeline.task.run.id` | which run of it, to find it in `berimbau log` |
| `cicd.pipeline.task.run.result`, `cicd.pipeline.result` | what failed |
| `berimbau.outcome` | how it ended, in berimbau's words |
| `berimbau.attempt` | how much of the time was retries |
| `berimbau.agent` | which agent costs most (why did the agy card's build time out) |
| `berimbau.flow` | before or after a change to a check |
| `berimbau.park.reason` | why is the card stuck |
| `berimbau.run.timed_out`, `berimbau.run.timeout_s` | why did it time out |
| `berimbau.run.cpu.user_s`, `.cpu.system_s` | where does CPU go |
| `berimbau.run.memory.peak_bytes`, `.io.read_bytes`, `.io.write_bytes` | what else does the machine run out of |
| `berimbau.machine.load1_start`, `.load1_end` | can I raise wip |
| `host.name` | which machine |

Tokens and cost are not sent: no question found in the search needs them in a trace.

## Where the conventions do not fit

The `cicd.*` attribute names and result values used here are in OpenTelemetry semantic
conventions 1.43.0, as generated in the Go module `go.opentelemetry.io/otel@v1.47.0`
(`semconv/v1.43.0`). The online document was not read, so a later version was not checked.

- A card lives for days and waits on people; a pipeline run usually does not.
- A step visit is neither a pipeline run nor a task run. It carries the task attributes.
- There is no result for `not_yet` (sent as `failure`) or `needs_human` (sent as `skip`).
  A step left by `rejected` is `failure`; one left by `moved`, which a person or a route uses
  in either direction, is `skip`. A run closed by a cancel or a move (`cancelled`,
  `superseded`) is `cancellation`. `berimbau.outcome` keeps the raw word.
- A run whose card was moved or cancelled while it ran stays under the visit that claimed it,
  and can end after that visit's span does.

## What the numbers do not say

- They are the kernel's rusage for the agent and the descendants that were waited for.
  Orphans, detached processes and those the final group kill takes are not counted, so a
  run that timed out can undercount.
- Peak memory is the largest single process, not the tree. On Linux it also has a floor: the
  memory of the berimbau process that started the run carries across `exec`, so a check that
  runs `true` shows about 11 MB. A peak near that says only "no more than this".
- I/O is disk blocks times 512, not the bytes passed to read and write: what the page cache
  served is not there. Writing 50 MiB counted 52428800 bytes (also when the file was removed
  before writeback), reading it from the page cache 0, reading it with `O_DIRECT` 52428800.
  `/proc/<pid>/io` is no alternative: on Linux 6.18 (WSL2) it is `permission denied` for a
  child that has exited and is not yet reaped (`waitid` with `WNOWAIT`), so rusage it is.
- Recorded CPU against `/proc/<pid>/stat` of the agent's group, read from outside: over 5
  minutes on 12 cores, 41 runs of about 7 to 10 s of CPU, 4 m 49.1 s recorded and 4 m 48.3 s
  sampled, worst run 0.43% apart. The margin, stated beforehand, is 5% of the sampled time or
  300 ms if that is more. **The one-hour comparison was not run.** It is:

      go test -count=1 -v -timeout 75m ./internal/supervise -run TestCPUAgainstSampler -args -cpu-compare=1h

  Each of those agents waits for its children. It says nothing about processes that are not
  waited for (the first point above).
- macOS has no load average here.
- Runs from before this was built have no resource numbers.
- Calls inside a run are not spans; `scripts/run-times` reads those.
- A landing check, and a check without its kept record, ends at the event's time.

## Cost

Recording is one `getrusage` result the reaping already returns, two reads of
`/proc/loadavg` a run, and one small file kept per check in `.berimbau/runs/<card>/checks/`.
The numbers are in a run's `exit.json`, and a check's `exit.json` is kept there as
`<event id>-<phase>-<index>.json` once its job directory goes. Both are local and never in an
event: an older engine on a shared store refuses event data it does not know.
The exporter runs only when configured, once per event of the kinds above. One measurement
(`scripts/verify --scenario otel-export`, linux/amd64, a card of 4 spans): binary 14 MB,
8 to 12 ms of CPU to load the card and post it, peak memory at most 41 to 51 MB over two runs (an upper
bound: it includes the measuring script's own). A long card costs more; that was not measured.

The recording, on a loaded linux/amd64 machine (load 100 to 220): the two reads of
`/proc/loadavg` took 47 µs a run, and keeping a check's record (read, mkdir, atomic write of
400 B) 2.8 ms a check. With the exporter not configured, the exporter costs nothing; this
recording happens either way.
