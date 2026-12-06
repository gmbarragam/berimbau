package page

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The generator writes each input as a page body after this prefix and as a tag,
// and reads both back. The body is scrubbed in that context, which is why a leading
// byte-order mark survives in the tag and not in the body.
const goldenBodyPrefix = "# golden\n\n"

func TestScrubMatchesServerGoldens(t *testing.T) {
	raw, err := os.ReadFile("testdata/scrub/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Server  string
		Vectors []struct{ Name, Input, Body, Tag string }
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Vectors) != 66 {
		t.Fatalf("golden.json has %d vectors, want 66", len(golden.Vectors))
	}
	for _, v := range golden.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			if got := Scrub(goldenBodyPrefix + v.Input); got != goldenBodyPrefix+v.Body {
				t.Errorf("body\n input %q\n   got %q\n  want %q", v.Input, got[min(len(got), len(goldenBodyPrefix)):], v.Body)
			}
			if got := Scrub(v.Input); got != v.Tag {
				t.Errorf("tag\n input %q\n   got %q\n  want %q", v.Input, got, v.Tag)
			}
		})
	}
}

// sanitizer_vectors.json is a copy of ai-memory's tests/fixtures/sanitizer_vectors.json,
// asserted as its shared_sanitizer_vectors_hold test does.
func TestScrubHoldsAIMemorySharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/scrub/sanitizer_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Credentials, Invisibles, Unchanged []string
		KeyBodyLine                        string `json:"key_body_line"`
		KeyBlocks                          []struct {
			Input string
			Kept  []string
		} `json:"key_blocks"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, secret := range v.Credentials {
		head, tail := secret[:len(secret)/2], secret[len(secret)/2:]
		for _, inv := range v.Invisibles {
			out := Scrub("key " + head + inv + tail + " end")
			if !strings.Contains(out, "[REDACTED:") || strings.Contains(out, head) || strings.Contains(out, tail) ||
				!strings.HasPrefix(out, "key ") || !strings.HasSuffix(out, " end") {
				t.Errorf("%q inside %s: %q", inv, secret, out)
			}
		}
	}
	for _, b := range v.KeyBlocks {
		out := Scrub(b.Input)
		if !strings.Contains(out, "[REDACTED:private_key]") || strings.Contains(out, v.KeyBodyLine) {
			t.Errorf("%q -> %q", b.Input, out)
		}
		for _, kept := range b.Kept {
			if !strings.Contains(out, kept) {
				t.Errorf("%q -> %q lost %q", b.Input, out, kept)
			}
		}
	}
	for _, text := range v.Unchanged {
		if got := Scrub(text); got != text {
			t.Errorf("changed %q -> %q", text, got)
		}
	}
}

// Exact outputs asserted by sanitize.rs's own tests.
func TestScrubMatchesAIMemoryUnitTests(t *testing.T) {
	const line = "b3BlbnNzaC1rZXktdjEAAAAA"
	hidden := ""
	for _, c := range "hidden note" {
		hidden += string(0xe0000 + c)
	}
	for _, c := range []struct{ in, want string }{
		{"$ head -3 key.pem\n-----BEGIN PRIVATE KEY-----\n" + line + "\n" + line + "\n$ ls", "$ head -3 key.pem\n[REDACTED:private_key]\n$ ls"},
		{"-----BEGIN RSA PRIVATE KEY-----\r\n" + line + "\r\n" + line + "\r\n", "[REDACTED:private_key]\r\n"},
		{`{"stdout":"-----BEGIN OPENSSH PRIVATE KEY-----\n` + line + `\n` + line + `"}`, `{"stdout":"[REDACTED:private_key]"}`},
		{"  -----BEGIN EC PRIVATE KEY-----\n  " + line + "\n  " + line[:20], "  [REDACTED:private_key]"},
		{"-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF\n\n" + line + "\n", "[REDACTED:private_key]\n"},
		{"-----BEGIN PRIVATE KEY-----\nMIIEeyJ" + strings.Repeat("A", 50) + "\n" + line + "\n", "[REDACTED:private_key]\n"},
		{"before\n-----BEGIN PGP PRIVATE KEY BLOCK-----\nVersion: 1\n\n" + line + "\n-----END PGP PRIVATE KEY BLOCK-----\nafter", "before\n[REDACTED:private_key]\nafter"},
		{"X-Api-Key: Bearer FAKEfakeFAKEfake0123456789", "X-Api-Key: [REDACTED:bearer_token]"},
		{"token=ghp_FAKEfakeFAKEfakeFAKEfake012345678", "token=[REDACTED:github_token]"},
		{"visible" + hidden + " text", "visible text"},
		{"a\u2062b\ufeffc", "abc"},
		{"\U0001f3f4\U000e0067\U000e0062 x", "\U0001f3f4 x"},
		{"Idempotency-Key: 00000000-0000-0000-0000-000000000000", "Idempotency-Key: 00000000-0000-0000-0000-000000000000"},
		{"planning the pit-stop-strategy-analysis for turn 4", "planning the pit-stop-strategy-analysis for turn 4"},
	} {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("Scrub(%q)\n   got %q\n  want %q", c.in, got, c.want)
		}
	}
}

func TestScrubStaysFastOnAdversarialHyphenRuns(t *testing.T) {
	name := "X" + strings.Repeat("-a", 4000)
	secret := strings.Repeat("F", 40)
	if out := Scrub(name + "-auth-token: " + secret); strings.Contains(out, secret) {
		t.Errorf("leaked: %q", out[len(out)-60:])
	}
	if in := name + "-harmless: " + secret; Scrub(in) != in {
		t.Error("over-redacted the harmless header")
	}
}
