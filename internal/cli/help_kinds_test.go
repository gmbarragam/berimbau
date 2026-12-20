package cli

import (
	"slices"
	"strings"
	"testing"

	"berimbau/internal/event"
)

// A notifier's kinds are checked against event.Kinds, so the config topic lists them all.
func TestConfigTopicListsEveryNotifierKind(t *testing.T) {
	_, list, ok := strings.Cut(helpText("topic-config"), "One or more of:")
	list, _, closed := strings.Cut(list, "flow_behind") // the list's last item
	if !ok || !closed {
		t.Fatal("no kinds list in the config topic")
	}
	words := strings.Fields(list)
	for _, k := range event.Kinds() {
		if !slices.Contains(words, string(k)) {
			t.Errorf("kinds list omits %s", k)
		}
	}
}
