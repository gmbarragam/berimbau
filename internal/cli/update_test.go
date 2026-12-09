package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/flow"
)

func TestUpdateOutputSaysWhichCardsMovedAndWhy(t *testing.T) {
	r := engine.UpdateReport{Plan: flow.Plan{Action: flow.Publish, To: "bbbbbbbbbbbbbbbb"}, Event: "ev",
		Moved: []string{"c1"}, Pinned: []string{"c2", "c3"}, Why: map[string]string{"c2": "it is stopped"}}
	want := "flow bbbbbbbbbbbb is active (ev)\n" +
		"card c1 continues on flow bbbbbbbbbbbb\n" +
		"card c2 stays on its flow: it is stopped\n" +
		"card c3 runs on another flow: `berimbau take c3` to continue\n"
	if got := updateText(r); got != want {
		t.Errorf("text:\n%s\nwant:\n%s", got, want)
	}
	for report, want := range map[*engine.UpdateReport][]string{
		&r: {`"moved":["c1"]`, `"why":{"c2":"it is stopped"}`},
		{}: {`"moved":[]`, `"pinned":[]`, `"why":{}`},
	} {
		out, err := json.Marshal(jsonOf(*report))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range want {
			if !strings.Contains(string(out), s) {
				t.Errorf("JSON %s lacks %s", out, s)
			}
		}
	}
}
