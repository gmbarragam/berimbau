// Package archtest holds the rules about the repository as a whole, and the layer map:
// every package of the module, the layer it is in and what it is. Its tests are those
// rules, among them that a package imports only packages of its own layer or below.
package archtest

// Package is one directory of the module that holds Go files.
type Package struct{ Path, Says string } // Path is relative to the module root, slashes; "." is the root

// Layer is a group of packages that may import each other and the layers before it.
type Layer struct {
	Name, Says string
	Packages   []Package
}

// Layers is the map, bottom to top; a package imports its own layer or below.
var Layers = []Layer{
	{"base", "Small pieces the rest is built from.", []Package{
		{".", "The files of this repository's own board that `berimbau init --auto-merge` writes into a project."},
		{"docs", "The documents the binary prints."},
		{"internal/stamp", "The type of the wall-clock times berimbau stores, which cannot be ordered or subtracted."},
		{"internal/ids", "Mints the lowercase ULIDs every event, path and CLI line uses."},
		{"internal/atomicfile", "Replaces a file's content in one step, so a reader sees the old or the new."},
		{"internal/store/internal/linkfile", "Writes a file once: of several writers exactly one wins."},
		{"internal/spantrace", "The optional recorder of where berimbau's own time goes."},
		{"kit/runner", "The Claude runner the binary writes into a project."},
	}},
	{"records", "The events, how they are stored and the state they fold into.", []Package{
		{"internal/event", "The event envelope, the data each kind carries and the rules its values follow."},
		{"internal/page", "Maps an event to the ai-memory page that stores it and back."},
		{"internal/store", "The seam to ai-memory: the page calls berimbau makes, and nothing more."},
		{"internal/store/filestore", "The page store on a local directory, behaving like ai-memory."},
		{"internal/store/sqlitestore", "The page store in one SQLite file, behaving like ai-memory."},
		{"internal/store/aimemory", "The page store on an ai-memory server."},
		{"internal/backup", "The file a board's events are backed up to and restored from."},
		{"internal/eventlog", "The one place events are encoded, written and read."},
		{"internal/state", "Folds a card's history into its current state."},
	}},
	{"services", "What the engine works with: the board, the config, runs, processes and git.", []Package{
		{"internal/board", "Reads the board file: the steps, their agents and checks, and their limits."},
		{"internal/config", "Reads the machine's config: who is acting, on which machine, and where events are stored."},
		{"internal/boards", "The registry of the boards on this machine."},
		{"internal/proc", "Identifies processes across restarts and signals agent groups."},
		{"internal/contract", "The agent and check contract: run files, environment and what an exit means."},
		{"internal/supervise", "Runs one agent or check as a detached process that leaves its result in the run directory."},
		{"internal/notify", "What a notifier pass needs besides the events: its cursor, running it and its failure log."},
		{"internal/machine", "What every board on one machine shares through files: the launch lock and the wake file."},
		{"internal/flow", "The flow version seam: what this checkout's flow files are in git."},
		{"internal/flow/gitrepo", "The flow repository over the git command line, the only package that runs git."},
		{"internal/systemd", "The one place that writes and drives a systemd user unit."},
		{"internal/upgrade", "Replaces the installed berimbau binary and learns of a newer release."},
	}},
	{"engine", "Moves the cards.", []Package{
		{"internal/engine", "Runs the board: the CLI commands that write one event each, and tick."},
	}},
	{"views", "What is read out of the histories.", []Package{
		{"internal/graph", "Draws a board's flow as Mermaid, Graphviz dot or terminal text."},
		{"internal/report", "Rebuilds a card's merge-decision record from its history alone."},
		{"internal/stats", "Counts what happened on a board in a time window."},
		{"internal/lessons", "Collects and groups the reasons people gave on a board."},
	}},
	{"cli", "The command line.", []Package{
		{"internal/cli", "Parses arguments, wires the engine to the project and writes text or JSON."},
	}},
	{"cmd", "The binary.", []Package{
		{"cmd/berimbau", "The berimbau command, which runs a board of cards moved by events."},
	}},
	{"tooling", "Test support and repository tools; nothing below may import it.", []Package{
		{"internal/archtest", "The rules about the repository as a whole, and this map."},
		{"internal/testenv", "Makes the tests hermetic to the caller's BERIMBAU_* variables."},
		{"internal/ids/idstest", "The test support of package ids."},
		{"internal/flow/flowtest", "The test support of package flow."},
		{"internal/store/storetest", "The conformance suite every page store must pass."},
		{"internal/store/filestore/filestoretest", "Tampers with a file store, for tests."},
		{"scripts", "The tests of the scripts in this directory."},
		{"scripts/changed", "Tests the packages that differ from origin/main, and their importers."},
		{"scripts/cli-surface", "Prints the command line of this checkout, for the compat folder freeze-release writes."},
		{"scripts/release-next", "Says what the next release is, from the commits since the last release tag."},
		{"scripts/run-times", "Says where the time of a board's agent runs went, from the files they left."},
		{"scripts/test-value", "Measures which tests earn their place, by mutating one package."},
		{"scripts/timed", "Runs a command and prints its exit code and wall time."},
	}},
}
