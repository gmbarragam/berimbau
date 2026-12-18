package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fromTheFuture hand-writes a newer berimbau's page on card: its first event with another
// kind and a later id. The file store keeps a page as a directory of versions.
func (p *project) fromTheFuture(card string) {
	p.t.Helper()
	found, _ := filepath.Glob(filepath.Join(p.root, ".berimbau", "store", "*", "*", "cards", card, "events", card+".md"))
	if len(found) == 0 {
		found, _ = filepath.Glob(filepath.Join(p.root, ".berimbau", "store", "*", "cards", card, "events", card+".md"))
	}
	if len(found) != 1 {
		p.t.Fatalf("the page of card %s: %v", card, found)
	}
	data, err := os.ReadFile(filepath.Join(found[0], "v000001.json"))
	if err != nil {
		p.t.Fatal(err)
	}
	var version map[string]any
	if err := json.Unmarshal(data, &version); err != nil {
		p.t.Fatal(err)
	}
	newer := "7" + card[1:] // sorts after every id minted now
	body := version["body"].(string)
	body = strings.Replace(body, `"kind":"card_created"`, `"kind":"from_the_future"`, 1)
	body = strings.Replace(body, `"id":"`+card+`"`, `"id":"`+newer+`"`, 1)
	version["id"], version["body"] = "future-"+newer, body
	version["path"] = "cards/" + card + "/events/" + newer + ".md"
	out, err := json.Marshal(version)
	if err != nil {
		p.t.Fatal(err)
	}
	write(p.t, filepath.Join(filepath.Dir(found[0]), newer+".md", "v000001.json"), string(out), 0o644)
}

// TestStatusListsCardsWhenBoardDoesNotLoad: a board.toml that does not load must not stop
// status from listing every card, a card with an event from a newer engine included, and
// it says why the board does not load.
func TestStatusListsCardsWhenBoardDoesNotLoad(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cards   int
		newer   bool
		broken  string
		wantWhy string
	}{
		{"broken toml + newer event", 2, true, "[[step\nid = \n", "board does not load"},
		{"broken toml, no newer event", 2, false, "[[step\nid = \n", "board does not load"},
		{"wip 2 without workspace hook, newer event", 2, true, plainSteps, "wip = 2 needs a workspace hook"},
		{"no cards, broken toml", 0, false, "[[step\nid = \n", "board does not load"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t, plainSteps, nil)
			p.run("update", "--yes")
			var cards []card
			for i := range tc.cards {
				var c card
				p.ok(&c, "add", "--no-take", "card number "+string(rune('a'+i)))
				cards = append(cards, c)
			}
			if tc.newer {
				p.fromTheFuture(cards[0].ID)
			}
			write(t, filepath.Join(p.root, ".berimbau", "board.toml"), tc.broken, 0o644)
			if strings.HasPrefix(tc.wantWhy, "wip") {
				cfg := filepath.Join(p.root, "config.toml")
				old, err := os.ReadFile(cfg)
				if err != nil {
					t.Fatal(err)
				}
				write(t, cfg, string(old)+"wip = 2\n", 0o644)
			}
			out, errOut, code := p.run("status")
			if code != 0 {
				t.Fatalf("status: exit %d\n%s%s", code, out, errOut)
			}
			for i, c := range cards {
				if !strings.Contains(out, "card number "+string(rune('a'+i))) {
					t.Errorf("status does not list card %s:\n%s", c.ID, out)
				}
			}
			if tc.cards == 0 && strings.Contains(out, "card number") {
				t.Errorf("status lists a card on an empty board:\n%s", out)
			}
			if got := out + errOut; !strings.Contains(got, tc.wantWhy) {
				t.Errorf("status does not say %q:\n%s%s", tc.wantWhy, out, errOut)
			}
		})
	}
}
