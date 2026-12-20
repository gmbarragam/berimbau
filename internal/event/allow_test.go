package event

import "testing"

func TestAllowedPathRules(t *testing.T) {
	for _, p := range []string{".berimbau/checks/tests", ".berimbau/board.toml", ".berimbau/new"} {
		if err := AllowedPath(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for _, p := range []string{"", "/abs", "/.berimbau/a", ".berimbau", ".berimbau/", "x/y", ".berimbau/../x", ".berimbau//a",
		".berimbau/*", ".berimbau/a?", ".berimbau/[a]", ".berimbau/runs/a", ".berimbau/runs", ".berimbau/a\nb", ".BERIMBAU/a"} {
		if AllowedPath(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
	e := valid()
	e.Kind, e.Text = Allowed, nil
	for data, ok := range map[string]bool{`{"paths":[".berimbau/a"]}`: true, `{"paths":[]}`: false, `{"paths":[".berimbau/*"]}`: false} {
		e.Data = []byte(data)
		if err := Validate(e); (err == nil) != ok {
			t.Errorf("%s: %v", data, err)
		}
	}
}
