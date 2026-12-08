# tclock-berimbau

A read-only widget for [Akita's `tclock`](https://github.com/akitaonrails/clock-tui): a glance at the
clock shows what berimbau is doing and what waits for you, in the clock's theme. It runs only
`berimbau status --json` and `berimbau inbox --json`, reads each project's step order from
`.berimbau/board.toml`, writes nothing and never acts on a card. The engine does not depend on it.

```
● Berimbau · 1 waits on you · 1 running · 1 queued

▲ shop waits on you Pick the database for orders build 2/4 · agent_needs_human · Which database should orders use, …
✔ shop running      Charge at delivery           build 2/4 · turn 14
✔ shop queued       WhatsApp reminders           plan 1/4
```

## Requirements

- python3 3.11 or newer (standard library only)
- `berimbau` on `PATH`, with its `config.toml`
- Akita's `tclock` (the widget follows the widget contract of v0.16.0)

## Install

Copy or symlink the script onto your `PATH`:

```sh
ln -s "$PWD/kit/tclock/tclock-berimbau" ~/.local/bin/tclock-berimbau
```

Then add it to tclock's `config.toml`:

```toml
[clock]
widget_themes = ["nerv", "evangelion", "default"]

[[clock.widgets]]
title = ""
command = "tclock-berimbau"
refresh_secs = 60          # 300 with the ai-memory store
position = "bottom"

[[clock.widgets.popup_actions]]
key = "d"
label = "details"
args = ["--details"]
```

## Projects

`~/.config/berimbau/tclock.toml` (or under `$XDG_CONFIG_HOME`), one entry per project:

```toml
[[project]]
path = "~/code/webshop"
name = "shop"                          # optional; default: the directory's name

[[project]]
path = "~/code/berimbau"
config = "~/.config/berimbau/me.toml"  # optional; sets BERIMBAU_CONFIG
```

`--project PATH[=CONFIG]` (repeatable) replaces the file. With neither, the widget shows the current
directory if it has `.berimbau/`.

## What it shows

One entry per card, in this order, across all projects:

| State | Which cards |
|---|---|
| `waits on you` | the card has an inbox item, even if it is also running or queued |
| `running` | status `running`, no inbox item |
| `queued` | taken here, `idle` or `interrupted`, no hold, no inbox item (drawn dim) |

Other cards are not shown. The widget shows at most 6 lines and then `+N more · press d`. A card that
waits shows its reason and the first 60 characters of the detail, cut further when the line is narrow.
`--details` (the `d` popup) shows every card once, each reason with its full detail, the step trail and
the command to run.

The width is `TCLOCK_WIDGET_WIDTH`, then `COLUMNS`, then 100 (`--width N` beats both). Long titles
and details are cut; `NO_COLOR` turns colour off.

## Themes

`--theme`, then `TCLOCK_BERIMBAU_THEME`, then `TCLOCK_WIDGET_THEME` (which tclock sets, so `Shift+T`
changes the widget too), then `default`. `default`, `evangelion` and `nerv` are built in;
`--list-themes` prints all names.

The built-in codes (SGR), taken from `tclock-system-health` v0.16.0:

| Theme | `G` ok | `Y` warn | `R` error | `D` secondary | `B` title | `LBL` label |
|---|---|---|---|---|---|---|
| `default` | `32` | `33` | `31` | `2` | `1` | `1;36` |
| `evangelion` | `38;5;118` | `38;5;208` | `38;5;196` | `38;5;103` | `1;38;5;171` | `1;38;5;99` |
| `nerv` | `38;5;48` | `38;5;214` | `38;5;196` | `38;5;242` | `1;38;5;214` | `1;38;5;208` |

Your own go in `~/.config/berimbau/tclock-themes.toml` and win over a built-in of the same name:

```toml
[themes.meu]
ok = "#3AA99F"      # running
warn = "#DA702C"    # waits on you
err = "#D14D41"     # failures
dim = "242"         # secondary, queued
title = "white"     # "Berimbau" in the header
label = "#4385BE"   # project name
glyphs = ["◆", "▲", "▣"]   # ok, warn, err (optional)
```

A colour is a name (`black red green yellow blue magenta cyan white gray`), `#rrggbb`, or a 0–255
index (`"171"` or `"colour171"`). A key you leave out comes from `default`. A bad colour drops only
its theme, and the first line says so.

## When something fails

Each failure is one line with the theme's error glyph. The other projects still show, and the exit code
is always 0.

| Line | Why |
|---|---|
| `▣ berimbau not found` | no `berimbau` on `PATH` |
| `▣ <project> store unavailable` | exit 3, or no answer in 8 s |
| `▣ <project> no board` | no such directory, or no `.berimbau/` in or above it |
| `▣ <project> error: <reason>` | anything else, including bad JSON |
| `▣ berimbau widget needs python 3.11 or newer` | older python3 |

## Tests

`python3 -m unittest` in this directory runs against a fake `berimbau`. `go test ./kit/tclock/` runs
that and also the widget against the real binary on a scratch board (`-v` prints the output).
