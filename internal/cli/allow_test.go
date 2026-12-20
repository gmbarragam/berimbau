package cli_test

import (
	"strings"
	"testing"
)

func TestCardAndReportShowGrant(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	if _, errOut, code := p.run("allow", c.ID, ".berimbau/checks/tests"); code != 0 {
		t.Fatalf("allow: exit %d, %s", code, errOut)
	}
	shows := func(want string, args ...string) {
		t.Helper()
		if out, errOut, _ := p.run(args...); !strings.Contains(out, want) {
			t.Errorf("%v: no %q in %q %s", args, want, out, errOut)
		}
	}
	shows("allowed: .berimbau/checks/tests (by github:ana)\n", "card", c.ID)
	shows("\"path\": \".berimbau/checks/tests\",\n      \"by\": \"github:ana\"", "card", c.ID, "--json")
	shows(".berimbau/checks/tests", "report", c.ID)
	p.run("cancel", c.ID)
	if out, _, _ := p.run("card", c.ID); strings.Contains(out, "allowed: ") {
		t.Errorf("the grant outlived cancel: %q", out)
	}
	shows(".berimbau/checks/tests", "report", c.ID)

	t.Setenv("BERIMBAU_CONTRACT", "1")
	if _, errOut, code := p.run("allow", c.ID, ".berimbau/a"); code != 1 || !strings.Contains(errOut, "people commands") {
		t.Errorf("inside an agent: exit %d, %q", code, errOut)
	}
}
