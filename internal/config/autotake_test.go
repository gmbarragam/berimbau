package config_test

import "testing"

func TestLoadAutoTake(t *testing.T) {
	for line, want := range map[string]bool{"": false, "auto_take = true": true, "auto_take = false": false} {
		c, err := load(t, "identity = \"github:ana\"\n"+line+"\n")
		if err != nil || c.AutoTake != want {
			t.Errorf("%q: %+v, %v; want AutoTake %v", line, c, err, want)
		}
	}
	if _, err := load(t, "identity = \"github:ana\"\nauto_take = \"yes\"\n"); err == nil {
		t.Error(`auto_take = "yes" loaded`)
	}
}
