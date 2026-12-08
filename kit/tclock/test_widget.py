"""Tests for kit/tclock/tclock-berimbau against a fake `berimbau` on PATH.

Run from kit/tclock:  python3 -m unittest
The fake answers from a scenario directory per project (named like the project
folder): status.json, inbox.json, and optionally exit, stderr, sleep.
"""

import importlib.machinery
import importlib.util
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest

KIT = os.path.dirname(os.path.abspath(__file__))
WIDGET = os.path.join(KIT, "tclock-berimbau")
README = os.path.join(KIT, "README.md")

FAKE = """#!/bin/sh
d="$FAKE_BERIMBAU/$(basename "$PWD")"
echo "$PWD|$BERIMBAU_CONFIG|$*" >> "$FAKE_BERIMBAU/calls.log"
[ -f "$d/sleep" ] && exec sleep "$(cat "$d/sleep")"
[ -f "$d/stderr" ] && cat "$d/stderr" >&2
[ -f "$d/exit" ] && exit "$(cat "$d/exit")"
exec cat "$d/$1.json"
"""

ANSI = re.compile(r"\033\[[0-9;]*m")


def card(title, status="running", step="build", **kw):
    c = {"id": "01card-" + title, "title": title, "step": step, "status": status, "reason": "", "detail": "",
         "attempts": 0, "active": None, "consent": None, "progress": None, "hold": None}
    c.update(kw)
    return c


def taken(title, status="idle", **kw):
    return card(title, status, consent={"by": "github:ana"}, **kw)


def item(title, kind="gate", reason="gate", **kw):
    i = {"kind": kind, "card": "01item-" + title, "title": title, "step": "validate", "reason": reason, "detail": ""}
    i.update(kw)
    return i


def held(c, kind="held", reason="agent_needs_human", **kw):
    """The inbox item of a status card."""
    return item(c["title"], kind, reason, card=c["id"], step=c["step"], **kw)


class WidgetTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.tmp)
        self.bin = os.path.join(self.tmp, "bin")
        os.mkdir(self.bin)
        fake = os.path.join(self.bin, "berimbau")
        with open(fake, "w") as f:
            f.write(FAKE)
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IXUSR)
        self.scen = os.path.join(self.tmp, "scen")
        os.mkdir(self.scen)

    def project(self, name, cards=(), items=(), steps=None, **files):
        """A project folder plus its scenario; returns the folder. steps writes .berimbau/board.toml."""
        path = os.path.join(self.tmp, "proj", name)
        os.makedirs(path)
        if steps:
            os.mkdir(os.path.join(path, ".berimbau"))
            with open(os.path.join(path, ".berimbau", "board.toml"), "w") as f:
                f.write("".join('[[step]]\nid = "%s"\nrole = "execution"\n\n' % s for s in steps))
        d = os.path.join(self.scen, name)
        os.mkdir(d)
        for fname, data in (("status.json", {"cards": list(cards)}), ("inbox.json", {"items": list(items)})):
            with open(os.path.join(d, fname), "w") as f:
                json.dump(data, f)
        for fname, text in files.items():
            with open(os.path.join(d, fname), "w") as f:
                f.write(text)
        return path

    def config_file(self, name, text):
        d = os.path.join(self.tmp, "xdg", "berimbau")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, name), "w") as f:
            f.write(text)

    def themes_file(self, text):
        self.config_file("tclock-themes.toml", text)

    def run_widget(self, *args, env=None, color=False, path=None, cwd=None):
        e = {"PATH": (self.bin + ":/usr/bin:/bin") if path is None else path, "HOME": self.tmp,
             "FAKE_BERIMBAU": self.scen, "XDG_CONFIG_HOME": os.path.join(self.tmp, "xdg"), "PYTHONDONTWRITEBYTECODE": "1"}
        if not color:
            e["NO_COLOR"] = "1"
        e.update(env or {})
        r = subprocess.run([sys.executable, WIDGET, *args], env=e, capture_output=True, text=True, encoding="utf-8",
                           cwd=cwd or self.tmp, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        return r.stdout.rstrip("\n").split("\n")

    def calls(self):
        with open(os.path.join(self.scen, "calls.log")) as f:
            return f.read().splitlines()

    # ---- layout

    def test_header_blank_line_and_aligned_rows(self):
        p = self.project("webshop", cards=[card("Charge at delivery", step="review", active={"attempt": 2}, progress={"turns": 14}),
                                           card("WhatsApp reminders", step="build", progress={"turns": 31}), card("Old", status="done")],
                         items=[item("Pet allergies on the booking form", reason="gate", step="plan")])
        self.assertEqual(self.run_widget("--project", p), [
            "● Berimbau · 1 waits on you · 2 running",
            "",
            "▲ webshop waits on you Pet allergies on the booking form plan · gate",
            "✔ webshop running      Charge at delivery                review · attempt 2 · turn 14",
            "✔ webshop running      WhatsApp reminders                build · turn 31",
        ])

    def test_idle_header(self):
        p = self.project("c", cards=[card("t", status="done")])
        empty = self.project("e")
        self.assertEqual(self.run_widget("--project", p), ["● Berimbau · idle"])
        self.assertEqual(self.run_widget("--project", empty), ["● Berimbau · idle"])
        (line,) = self.run_widget("--project", p, color=True)
        self.assertEqual(line, "\033[2m● Berimbau · idle\033[0m")

    def test_header_dot_takes_the_worst_colour(self):
        dot = lambda *a: re.match(r"\033\[([0-9;]*)m●", self.run_widget(*a, color=True)[0]).group(1)
        queue = self.project("q", cards=[taken("t")])
        run = self.project("r", cards=[card("t")])
        wait = self.project("w", items=[item("t")])
        bad = self.project("b", exit="3")
        args = lambda *ps: [x for p in ps for x in ("--project", p)]
        self.assertEqual(dot(*args(queue), "--theme", "nerv"), "38;5;242")
        self.assertEqual(dot(*args(queue, run), "--theme", "nerv"), "38;5;48")
        self.assertEqual(dot(*args(run, wait), "--theme", "nerv"), "38;5;214")
        self.assertEqual(dot(*args(run, wait, bad), "--theme", "nerv"), "38;5;196")

    def test_waits_first_across_projects(self):
        a = self.project("alpha", cards=[card("run-a")])
        b = self.project("beta", items=[item("wait-b")])
        lines = self.run_widget("--project", a, "--project", b)
        self.assertEqual(lines[0], "● Berimbau · 1 waits on you · 1 running")
        self.assertTrue(lines[2].startswith("▲ beta  waits on you wait-b"), lines)
        self.assertTrue(lines[3].startswith("✔ alpha running      run-a"), lines)
        self.assertEqual(len(lines), 4)

    def test_title_truncated_to_fit(self):
        long = "An extremely long card title that cannot possibly fit"
        p = self.project("a", cards=[card(long, step="validate")])
        lines = self.run_widget("--project", p, "--width", "40")
        self.assertLessEqual(max(len(l) for l in lines), 40)
        self.assertTrue("An extre" in lines[2] and "…" in lines[2] and lines[2].endswith("validate"), lines[2])

    def test_more_than_six_lines(self):
        p = self.project("a", cards=[card("r%d" % i) for i in range(5)], items=[item("w%d" % i) for i in range(3)])
        lines = self.run_widget("--project", p)
        self.assertEqual(len(lines), 2 + 6 + 1)
        self.assertEqual(lines[-1], "+2 more · press d")
        self.assertEqual([l[0] for l in lines[2:8]], ["▲"] * 3 + ["✔"] * 3)  # waiting first

    def test_exactly_six_has_no_more_line(self):
        p = self.project("a", items=[item("w%d" % i) for i in range(6)])
        self.assertEqual(len(self.run_widget("--project", p)), 8)

    def test_failures_count_towards_the_six(self):
        bad = self.project("bad", exit="3")
        p = self.project("a", items=[item("w%d" % i) for i in range(6)])
        lines = self.run_widget("--project", p, "--project", bad)
        self.assertEqual(len(lines), 2 + 6 + 1)
        self.assertEqual(lines[-1], "+1 more · press d")
        self.assertEqual(lines[-2], "✖ bad store unavailable")

    # ---- queued

    def test_queued_row_dim_after_running(self):
        p = self.project("a", cards=[taken("q1"), card("r"), taken("q2")])
        lines = self.run_widget("--project", p)
        self.assertEqual(lines[0], "● Berimbau · 1 running · 2 queued")
        self.assertEqual(lines[2:], ["✔ a running r  build","✔ a queued  q1 build", "✔ a queued  q2 build"])
        colored = self.run_widget("--project", p, color=True)
        for line in colored[3:]:
            self.assertTrue(line.startswith("\033[2m✔\033[0m"), line)
            self.assertIn("\033[2mqueued ", line)

    def test_interrupted_taken_card_is_queued(self):
        p = self.project("a", cards=[taken("i", status="interrupted")])
        self.assertEqual(self.run_widget("--project", p), ["● Berimbau · 1 queued", "", "✔ a queued i build"])

    def test_untaken_or_held_idle_card_is_not_queued(self):
        p = self.project("a", cards=[card("nobody", status="idle"), taken("away", hold={"reason": "taken_elsewhere"}),
                                     taken("gone", status="cancelled"), card("parked", status="awaiting_human")])
        self.assertEqual(self.run_widget("--project", p), ["● Berimbau · idle"])
        self.assertEqual(self.run_widget("--project", p, "--details"), ["● Berimbau · idle"])

    def test_queued_counted_beyond_row_limit(self):
        p = self.project("a", cards=[card("r%d" % i) for i in range(6)] + [taken("q%d" % i) for i in range(3)])
        lines = self.run_widget("--project", p)
        self.assertEqual(lines[0], "● Berimbau · 6 running · 3 queued")
        self.assertEqual(len(lines), 2 + 6 + 1)
        self.assertEqual(lines[-1], "+3 more · press d")
        details = "\n".join(self.run_widget("--project", p, "--details"))
        self.assertIn("queued  q2", details)  # no limit in the popup

    def test_queued_across_projects(self):
        a, b = self.project("alpha", cards=[taken("same")]), self.project("beta", cards=[taken("same")])
        self.assertEqual(self.run_widget("--project", a, "--project", b),
                         ["● Berimbau · 2 queued", "", "✔ alpha queued same build", "✔ beta  queued same build"])

    # ---- one entry per card

    def test_card_with_inbox_item_shown_once(self):
        c = card("Held one", status="awaiting_human", reason="agent_needs_human")
        p = self.project("a", cards=[c], items=[held(c)])
        for args in ([], ["--details"]):
            out = self.run_widget("--project", p, *args)
            self.assertEqual(out[0], "● Berimbau · 1 waits on you")
            self.assertEqual(sum("waits on you" in l for l in out[1:]), 1, out)

    def test_two_inbox_items_one_card(self):
        c = card("Two", status="awaiting_human")
        p = self.project("a", cards=[c], items=[held(c, "assigned", "assigned"), held(c)])
        lines = self.run_widget("--project", p)
        self.assertEqual(lines, ["● Berimbau · 1 waits on you", "", "▲ a waits on you Two build · agent_needs_human"])
        out = self.run_widget("--project", p, "--details")
        self.assertEqual(out[2:], ["▲ a waits on you  Two", "    agent_needs_human", "    assigned", "    build",
                                   "    berimbau approve|reject 01card-Two"])

    def test_reason_order(self):
        c = card("o", status="awaiting_human")
        kinds = ["assigned", "needs_take", "blocked", "failed"]
        p = self.project("a", cards=[c], items=[held(c, k, "r_" + k) for k in kinds])
        out = [l.strip() for l in self.run_widget("--project", p, "--details")]
        self.assertEqual([l for l in out if l.startswith("r_")], ["r_failed", "r_blocked", "r_needs_take", "r_assigned"])

    def test_running_card_with_inbox_item_waits(self):
        c = card("Busy")
        q = taken("Queued")
        p = self.project("a", cards=[c, q], items=[held(c, "assigned", "assigned"), held(q, "needs_take", "needs_take")])
        lines = self.run_widget("--project", p)
        self.assertEqual(lines[0], "● Berimbau · 2 waits on you")
        self.assertEqual(len(lines), 4)

    def test_inbox_card_missing_from_status(self):
        p = self.project("a", items=[item("Only inbox", step="plan", detail="look")])
        self.assertEqual(self.run_widget("--project", p)[2], "▲ a waits on you Only inbox plan · gate · look")

    # ---- held detail

    LONG = "0123456789" * 20

    def test_held_detail_cut_in_row_full_in_popup(self):
        c = card("h", status="awaiting_human")
        p = self.project("a", cards=[c], items=[held(c, detail=self.LONG)])
        row = self.run_widget("--project", p, "--width", "200")[2]
        self.assertTrue(row.endswith("agent_needs_human · " + self.LONG[:60] + "…"), row)
        out = self.run_widget("--project", p, "--details", "--width", "60")
        self.assertIn(self.LONG, "".join(l.strip() for l in out))
        self.assertLessEqual(max(len(l) for l in out), 60)

    def test_held_empty_detail_shows_reason_only(self):
        c = card("h", status="awaiting_human")
        p = self.project("a", cards=[c], items=[held(c)])
        self.assertTrue(self.run_widget("--project", p)[2].endswith("build · agent_needs_human"))

    def test_control_characters_stripped(self):
        c = card("a\x1b[2Jtitle\nsecond", status="awaiting_human")
        r = card("run", progress={"line": "x\x1b]0;pwn\x07\ny"})
        p = self.project("a", cards=[c, r], items=[held(c, detail="why\x1b[31m\nmore\rlast\x9b")])
        self.config_file("tclock.toml", '[[project]]\npath = "%s"\nname = "na\\u001bme"\n' % p)
        for args, count in (([], 4), (["--details"], None)):
            out = self.run_widget(*args)
            self.assertFalse([ch for ch in "".join(out) if ord(ch) < 32 or 127 <= ord(ch) < 160], out)
            self.assertIn("name", "\n".join(out))
            if count:
                self.assertEqual(len(out), count, out)
                self.assertIn("why[31m more last", self.run_widget(*args, "--width", "200")[2])

    # ---- trail

    STEPS = ["plan", "build", "pr", "review", "validate"]

    def trail_card(self):
        return self.project("t", cards=[card("Charge", step="pr")], steps=self.STEPS)

    def test_trail_from_board_toml(self):
        lines = self.run_widget("--project", self.trail_card())
        self.assertTrue(lines[2].endswith("plan ✓ ▸ build ✓ ▸ pr ● ▸ review ▸ validate"), lines[2])

    def test_trail_short_width(self):
        lines = self.run_widget("--project", self.trail_card(), "--width", "50")
        self.assertTrue(lines[2].endswith("pr 3/5"), lines[2])
        self.assertLessEqual(len(lines[2]), 50)
        self.assertNotIn("▸", lines[2])

    def test_one_trail_mode_for_all_lines(self):
        p = self.project("t", cards=[card("Charge", step="pr"), card("Other", step="review", progress={"turns": 14})],
                         steps=self.STEPS)
        lines = self.run_widget("--project", p, "--width", "68")  # the wide trail fits the first line but not the second
        self.assertTrue(lines[2].endswith("pr 3/5"), lines)
        self.assertTrue(lines[3].endswith("review 4/5 · turn 14"), lines)

    def test_trail_colours_passed_current_and_ahead(self):
        line = self.run_widget("--project", self.trail_card(), "--theme", "nerv", color=True)[2]
        self.assertIn("plan \033[38;5;48m✓", line)
        self.assertIn("pr \033[38;5;48m●", line)  # running: the current dot is ok-coloured
        self.assertTrue(line.endswith("review\033[38;5;242m ▸ \033[0mvalidate"), line)  # ahead: plain

    def test_trail_missing_or_bad_board(self):
        p = self.project("n", cards=[card("t", step="build")])
        self.assertEqual(self.run_widget("--project", p)[2:], ["✔ n running t build"])
        for i, text in enumerate(["[[step\n", "step = 3\n", "[[step]]\nrole = \"plan\"\n"]):
            q = self.project("bad%d" % i, cards=[card("t")], steps=["x"])
            with open(os.path.join(q, ".berimbau", "board.toml"), "w") as f:
                f.write(text)
            self.assertEqual(self.run_widget("--project", q)[2:], ["✔ bad%d running t build" % i])

    def test_trail_unknown_step(self):
        q = self.project("m", cards=[card("t", step="zzz")], steps=self.STEPS)
        self.assertEqual(self.run_widget("--project", q)[2:], ["✔ m running t zzz"])

    def test_trail_for_a_waiting_item_uses_its_step(self):
        p = self.project("w", items=[item("t", step="review")], steps=self.STEPS)
        self.assertIn("plan ✓ ▸ build ✓ ▸ pr ✓ ▸ review ● ▸ validate · gate", self.run_widget("--project", p)[2])

    # ---- width

    def test_width_env_order_and_bad_values(self):
        p = self.trail_card()
        narrow = lambda env, *a: self.run_widget("--project", p, *a, env=env)[2].endswith("pr 3/5")
        self.assertFalse(narrow({}))  # default 100
        self.assertTrue(narrow({"COLUMNS": "50"}))
        self.assertTrue(narrow({"COLUMNS": "200", "TCLOCK_WIDGET_WIDTH": "50"}))
        self.assertFalse(narrow({"TCLOCK_WIDGET_WIDTH": "50"}, "--width", "150"))
        for bad in ("abc", "0", "-5"):
            self.assertTrue(narrow({"TCLOCK_WIDGET_WIDTH": bad, "COLUMNS": "50"}), bad)
            self.assertFalse(narrow({"TCLOCK_WIDGET_WIDTH": bad, "COLUMNS": bad}), bad)

    def test_no_line_exceeds_the_width(self):
        c = card("A long title " * 5, status="awaiting_human", step="review")
        p = self.project("a-long-project-name", cards=[c, card("r", progress={"line": "y" * 90}), taken("q")],
                         items=[held(c, detail="word " * 40)], steps=self.STEPS)
        bad = self.project("bad", exit="1", stderr="boom " * 20 + "\n")
        self.themes_file('[themes.x]\nok = "no-such-colour-at-all"\n')
        for width in (8, 20, 45, 80):
            for args in ([], ["--details"]):
                out = self.run_widget("--project", p, "--project", bad, "--width", str(width), *args)
                self.assertLessEqual(max(len(l) for l in out), width, out)
        # The title goes before the state and the step.
        row = self.run_widget("--project", p, "--width", "56")[3]
        self.assertIn("waits on you A long", row)
        self.assertIn("review 4/5", row)

    # ---- projects and what it runs

    def test_reads_only_status_and_inbox_with_cwd_and_config(self):
        p = self.project("a")
        for args in ([], ["--details"]):
            self.run_widget("--project", p + "=/some/cfg.toml", *args)
        self.assertEqual(self.calls(), ["%s|/some/cfg.toml|status --json" % p, "%s|/some/cfg.toml|inbox --json" % p] * 2)
        self.assertEqual(os.listdir(p), [])

    def test_multiple_projects_each_own_config(self):
        a, b = self.project("alpha", cards=[card("x")]), self.project("beta", items=[item("y")])
        lines = self.run_widget("--project", a + "=/a.toml", "--project", b + "=/b.toml")
        self.assertEqual(lines[2:], ["▲ beta  waits on you y validate · gate", "✔ alpha running      x build"])
        self.assertIn("|/b.toml|inbox --json", self.calls()[-1])

    def test_projects_from_config_file(self):
        a = self.project("alpha", cards=[card("x")])
        b = self.project("beta")
        self.config_file("tclock.toml", '[[project]]\npath = "%s"\nconfig = "/c.toml"\n\n[[project]]\npath = "%s"\nname = "Second"\n' % (a, b))
        self.assertEqual(self.run_widget(), ["● Berimbau · 1 running", "", "✔ alpha running x build"])
        self.assertIn("|/c.toml|status", self.calls()[0])

    def test_cwd_with_board_is_the_fallback(self):
        p = self.project("here", items=[item("t")])
        os.mkdir(os.path.join(p, ".berimbau"))
        self.assertEqual(self.run_widget(cwd=p)[2:], ["▲ here waits on you t validate · gate"])

    # ---- palettes

    def test_no_color_has_no_escapes(self):
        p = self.project("a", cards=[card("x")], items=[item("y")])
        for out in self.run_widget("--project", p, "--theme", "nerv", env={"NO_COLOR": "1"}):
            self.assertNotIn("\033", out)

    def test_builtin_codes_match_readme(self):
        sys.dont_write_bytecode = True
        loader = importlib.machinery.SourceFileLoader("widget", WIDGET)
        widget = importlib.util.module_from_spec(importlib.util.spec_from_loader("widget", loader))
        sys.modules["widget"] = widget  # dataclass looks its module up
        loader.exec_module(widget)
        with open(README, encoding="utf-8") as f:
            table = re.findall(r"^\| `(\w+)` \|((?: `[0-9;]+` \|){6})$", f.read(), re.M)
        self.assertEqual(len(table), len(widget.BUILTIN))  # a duplicated row would vanish in the dict
        self.assertEqual({name: re.findall(r"[0-9;]+", codes) for name, codes in table},
                         {name: [t.codes[r] for r in widget.ROLES] for name, t in widget.BUILTIN.items()})
        self.assertEqual({n: "".join(t.glyphs) for n, t in widget.BUILTIN.items()},
                         {"default": "✔▲✖", "evangelion": "◆△▣", "nerv": "◆▲▣"})

    def test_builtin_palettes_paint_the_rows(self):
        want = {  # glyph codes: ok warn, then the project label
            "default": ("32", "33", "1;36", "✔", "▲"),
            "evangelion": ("38;5;118", "38;5;208", "1;38;5;99", "◆", "△"),
            "nerv": ("38;5;48", "38;5;214", "1;38;5;208", "◆", "▲"),
        }
        p = self.project("a", cards=[card("x")], items=[item("y")])
        for theme, (ok, warn, label, gok, gwarn) in want.items():
            lines = self.run_widget("--project", p, "--theme", theme, color=True)
            self.assertIn("\033[%sm%s\033[0m" % (warn, gwarn), lines[2])
            self.assertIn("\033[%sm%s\033[0m" % (ok, gok), lines[3])
            self.assertIn("\033[%sm%s\033[0m" % (label, "a"), lines[2])
        e = self.run_widget("--project", p, "--theme", "nerv", color=True)[0]
        self.assertTrue(e.startswith("\033[38;5;214m●\033[0m \033[1;38;5;214mBerimbau\033[0m"), e)

    def test_theme_precedence_and_unknown_theme_is_default(self):
        p = self.project("a", items=[item("y")])
        first = lambda *a, **k: self.run_widget("--project", p, *a, color=True, **k)[2]
        nerv = first("--theme", "nerv")
        self.assertEqual(first(env={"TCLOCK_WIDGET_THEME": "nerv"}), nerv)
        self.assertEqual(first(env={"TCLOCK_BERIMBAU_THEME": "nerv", "TCLOCK_WIDGET_THEME": "evangelion"}), nerv)
        self.assertEqual(first("--theme", "nerv", env={"TCLOCK_BERIMBAU_THEME": "evangelion"}), nerv)
        self.assertNotEqual(first(env={"TCLOCK_WIDGET_THEME": "evangelion"}), nerv)
        self.assertEqual(first(env={"TCLOCK_WIDGET_THEME": "unknown-theme"}), first("--theme", "default"))

    def test_list_themes(self):
        self.assertEqual(self.run_widget("--list-themes"), ["default", "evangelion", "nerv"])
        self.themes_file('[themes.meu]\nok = "green"\n')
        self.assertEqual(self.run_widget("--list-themes"), ["default", "evangelion", "nerv", "meu"])

    def test_palette_file_theme(self):
        self.themes_file('[themes.meu]\nok = "#3AA99F"\nwarn = "171"\n' +
                         'err = "colour9"\ndim = "gray"\ntitle = "white"\nlabel = "blue"\nglyphs = ["a", "b", "c"]\n')
        p = self.project("a", cards=[card("x")], items=[item("y")])
        lines = self.run_widget("--project", p, "--theme", "meu", color=True)
        self.assertIn("\033[38;5;171mb\033[0m", lines[2])
        self.assertIn("\033[38;2;58;169;159ma\033[0m", lines[3])
        self.assertIn("\033[34ma\033[0m", lines[2])  # label = blue, project "a"
        self.assertTrue(lines[0].startswith("\033[38;5;171m●"), lines[0])

    def test_user_theme_overrides_a_builtin_name(self):
        self.themes_file('[themes.nerv]\nok = "red"\nglyphs = ["x", "y", "z"]\n')
        p = self.project("a", cards=[card("x")])
        line = self.run_widget("--project", p, "--theme", "nerv", color=True)[2]
        self.assertTrue(line.startswith("\033[31mx\033[0m"), line)

    def test_invalid_colour_drops_only_that_theme(self):
        self.themes_file('[themes.bad]\nok = "chartreuse-ish"\n[themes.good]\nok = "red"\n')
        p = self.project("a", cards=[card("x")])
        lines = self.run_widget("--project", p, "--theme", "bad", color=True)
        self.assertTrue(ANSI.sub("", lines[0]).startswith("theme bad ignored: "), lines[0])
        self.assertIn("chartreuse-ish", lines[0])
        self.assertTrue(lines[0].startswith("\033[2m"))  # dim
        self.assertEqual(sum("ignored" in l for l in lines), 1)
        self.assertIn("\033[32m✔", lines[3])  # fell back to default
        self.assertEqual(self.run_widget("--list-themes"), ["default", "evangelion", "nerv", "good"])
        good = self.run_widget("--project", p, "--theme", "good", color=True)
        self.assertIn("\033[31m✔", good[3])

    def test_broken_themes_file_is_one_line_and_builtins_still_work(self):
        p = self.project("a", cards=[card("x")])
        for text in ("[themes.x\nnot toml", "themes = 3\n"):
            self.themes_file(text)
            lines = self.run_widget("--project", p, "--theme", "nerv")
            self.assertTrue(lines[0].startswith("tclock-themes.toml:"), lines[0])
            self.assertEqual(lines[1], "● Berimbau · 1 running")

    # ---- details

    def test_details(self):
        run = card("Run one", step="build", active={"attempt": 2}, progress={"turns": 2, "line": "editing"})
        gate = card("Parked", status="awaiting_human", reason="gate", step="validate")
        p = self.project("a", cards=[run, gate, taken("Next"), card("Fin", status="done")],
                         items=[held(gate, "gate", "gate", detail="needs ok\nsecond line"), item("Lost", "needs_take", "needs_take"),
                                item("Moved", "blocked", "flow_changed"), item("Dead", "failed", "attempts_exhausted")],
                         steps=self.STEPS)
        out = self.run_widget("--project", p, "--details")
        self.assertEqual(out[0], "● Berimbau · 4 waits on you · 1 running · 1 queued")
        text = "\n".join(out)
        for want in ("▲ a waits on you  Parked\n    gate: needs ok\n    second line\n"
                     "    plan ✓ ▸ build ✓ ▸ pr ✓ ▸ review ✓ ▸ validate ●\n    berimbau approve|reject 01card-Parked",
                     "berimbau take 01item-Lost", "berimbau take 01item-Moved", "berimbau card 01item-Dead",
                     "✔ a running  Run one\n    attempt 2 · turn 2 · editing\n    plan ✓ ▸ build ● ▸ pr ▸ review ▸ validate\n"
                     "    berimbau card 01card-Run one", "✔ a queued  Next"):
            self.assertIn(want, text)
        self.assertNotIn("Fin", text)

    def test_details_does_not_repeat_a_command_the_detail_names(self):
        p = self.project("a", items=[item("Lost", kind="needs_take", reason="needs_take", detail="run `berimbau take 01item-Lost`")])
        out = self.run_widget("--project", p, "--details")
        self.assertEqual(sum("berimbau take 01item-Lost" in line for line in out), 1, out)

    # ---- failures

    def test_berimbau_not_found(self):
        p = self.project("a")
        self.assertEqual(self.run_widget("--project", p, path="/nonexistent"), ["● Berimbau · idle", "", "✖ berimbau not found"])

    def test_store_unavailable_exit_3_and_other_projects_go_on(self):
        bad = self.project("bad", exit="3", stderr="berimbau: store unavailable\n")
        good = self.project("good", cards=[card("x")])
        lines = self.run_widget("--project", bad, "--project", good)
        self.assertEqual(lines[0], "● Berimbau · 1 running")
        self.assertEqual(lines[-1], "✖ bad store unavailable")
        self.assertTrue(lines[2].startswith("✔ good running x"), lines)
        self.assertEqual(self.run_widget("--project", bad, "--theme", "evangelion")[-1], "▣ bad store unavailable")

    def test_timeout_is_unavailable_and_fast(self):
        import time
        p = self.project("slow", sleep="30")
        t = time.time()
        self.assertEqual(self.run_widget("--project", p, "--timeout", "0.5")[2:], ["✖ slow store unavailable"])
        self.assertLess(time.time() - t, 10)

    def test_no_board(self):
        p = self.project("nb", exit="1", stderr="berimbau status: no .berimbau/ directory in /x or above it\n")
        self.assertEqual(self.run_widget("--project", p)[2:], ["✖ nb no board"])
        self.assertEqual(self.run_widget("--project", os.path.join(self.tmp, "missing-dir"))[2:], ["✖ missing-dir no board"])

    def test_other_error_is_short(self):
        p = self.project("e", exit="1", stderr="config: " + "bad " * 30 + "\n")
        line = self.run_widget("--project", p)[2]
        self.assertTrue(line.startswith("✖ e error: config: bad"), line)
        self.assertLessEqual(len(line), 60)

    def test_bad_json(self):
        p = self.project("j", **{"status.json": "not json"})
        good = self.project("good", cards=[card("x")])
        self.assertEqual(self.run_widget("--project", p, "--project", good)[2:], ["✔ good running x build", "✖ j error: bad json"])
        for i, doc in enumerate(["[1]", '{"cards": [1]}']):
            q = self.project("u%d" % i, **{"status.json": doc})
            self.assertEqual(self.run_widget("--project", q)[2:], ["✖ u%d error: unexpected json" % i])

    def test_bad_arguments_still_exit_0(self):
        self.assertEqual(self.run_widget("--width", "wide"), ["▣ error: bad arguments"])

    def test_nothing_configured(self):
        lines = self.run_widget()
        self.assertEqual(lines[0], "● Berimbau · idle")
        self.assertIn("no berimbau project", lines[2])

    def test_old_python_says_so(self):
        stub = os.path.join(self.tmp, "old")
        os.mkdir(stub)
        with open(os.path.join(stub, "tomllib.py"), "w") as f:
            f.write("raise ImportError('no tomllib')\n")
        self.assertEqual(self.run_widget(env={"PYTHONPATH": stub}), ["▣ berimbau widget needs python 3.11 or newer"])


if __name__ == "__main__":
    unittest.main()
