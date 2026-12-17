package event_test

import (
	"encoding/json"
	"testing"

	"berimbau/internal/event"
)

// With no key and no outside name, the data is what v0.2.0 wrote, byte for byte.
func TestNewFieldsOmittedWhenEmpty(t *testing.T) {
	for want, data := range map[string]any{
		`{"step":"plan","step_owner":"","role":"plan"}`:               event.CardCreatedData{Step: "plan", Role: "plan"},
		`{"epoch":"e","run":null,"fingerprint_hex":""}`:               event.ApprovedData{Epoch: "e"},
		`{"epoch":"e","from":"a","to":"b","step_owner":"","role":""}`: event.RejectedData{Epoch: "e", From: "a", To: "b"},
	} {
		got, err := json.Marshal(data)
		if err != nil || string(got) != want {
			t.Errorf("%T = %s, %v; want %s", data, got, err, want)
		}
	}
}
