package scripts

import "testing"

func TestThrowawayCIMustFail(t *testing.T) {
	t.Fatal("deliberate failure: ci must report it")
}
