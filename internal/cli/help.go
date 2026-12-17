package cli

import (
	"embed"
	"fmt"
	"io"
	"slices"
	"strings"

	"berimbau/docs"
)

// The help texts are plain files, embedded: overview.txt, one topic-<name>.txt per
// topic and one cmd-<name>.txt per command. The topic setup is docs/agent-setup.md.
//
//go:embed help/*.txt
var helpFiles embed.FS

// topics are the guides `berimbau help <topic>` prints, in the order the overview
// lists them.
var topics = []string{"setup", "start", "flow", "cards", "agents", "config", "plugins"}

// helpFlagNames are the flags of `help search`, all first and json second: help reads
// its own arguments, so it has no spec, and the help test reads this list.
var helpFlagNames = []string{"all", "json"}

// helpText returns the embedded text of a help file, or "".
func helpText(file string) string {
	b, err := helpFiles.ReadFile("help/" + file + ".txt")
	if err != nil {
		return ""
	}
	return string(b)
}

// overview is what `berimbau help` prints: the overview text with the command list.
func overview() string {
	return strings.Replace(helpText("overview"), "{commands}", strings.TrimRight(commandList, "\n"), 1)
}

// helpFor is the text for a topic or a command name, or "" when there is none.
func helpFor(name string) string {
	if name == "setup" {
		return docs.AgentSetup
	}
	if slices.Contains(topics, name) {
		return helpText("topic-" + name)
	}
	return helpText("cmd-" + name)
}

// isHelpFlag reports whether args ask for help before any "--".
func isHelpFlag(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "--help", "-help":
			return true
		}
	}
	return false
}

// help runs `berimbau help [<topic>|<command>|search <words>]`.
func help(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprint(stdout, overview())
		return exitOK
	case args[0] == "search":
		return helpSearch(args[1:], stdout, stderr)
	case len(args) > 1:
		return unknownHelp(stderr, "berimbau help: one topic or command at a time")
	case isHelpFlag(args):
		fmt.Fprint(stdout, helpText("cmd-help"))
		return exitOK
	}
	if why := removedName(args[0]); why != "" {
		return unknownHelp(stderr, "berimbau help: "+why)
	}
	text := helpFor(args[0])
	if text == "" {
		return unknownHelp(stderr, fmt.Sprintf("berimbau help: unknown topic or command %q", args[0]))
	}
	fmt.Fprint(stdout, text)
	return exitOK
}

// unknownHelp tells why the request failed and lists the topics.
func unknownHelp(stderr io.Writer, why string) int {
	fmt.Fprintf(stderr, "%s\n\ntopics:\n  %s\n\nberimbau help <command> shows one command; berimbau help lists them all.\n",
		why, strings.Join(topics, "\n  "))
	return exitInvalid
}
