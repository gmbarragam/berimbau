# Trace: where berimbau's own time goes

An optional, local recorder. It is off unless `BERIMBAU_TRACE` names a directory:

    BERIMBAU_TRACE=/tmp/berimbau-trace berimbau status

Unset or empty, nothing is created and nothing changes.

Every berimbau process then writes one file, `<unix ns>-<pid>.jsonl`, in that directory
(created with mode 0700, the file 0600), one JSON object per line:

    {"name":"log.list","proc":"<unix ns>-<pid>","id":3,"parent":1,"start":120345,"dur":88210,"attrs":{"rows":212}}

`start` and `dur` are nanoseconds; `start` counts from the process's first span. `parent`
is the `id` of the span this one ran inside (0: none), so the lines form a tree under the
`command` span. A line is written when its span ends.

## What is recorded

Names: `command`, `log.list`, `log.cards`, `fold`, and for the store `store.above.*` (the
calls the engine makes) and `store.below.*` (the calls the cache passes on to the backend),
each of `list`, `list_under`, `names`, `create`.

Attributes, all integers: `pages` and `page_ns` (page reads above the cache and their
time, counted on the span they ran in, not one span each), `below_pages` and
`below_page_ns` (those that reached the backend), `rows`, `cards`, `events`.

## What is never recorded

Paths, titles, card ids, arguments, the name of the command, prompts, transcripts and
output. A span takes a name and integer attributes from constants of the `spantrace`
package, and nothing else.

## Limits

- Files older than a day are removed when a process starts recording, and the oldest go
  while the directory holds more than 16 MiB. Only files with the trace name are touched.
- A process writes at most 5000 spans.
- A failure to open or write the file turns recording off for the rest of the process,
  silently; the command is not affected.
- The line format may change between versions.
