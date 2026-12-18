package ids_test

import (
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
)

func TestNewIsLowercaseAndAfterTheGivenID(t *testing.T) {
	clock := idstest.NewFakeClock(time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC))
	gen := idstest.NewSeeded(clock, 1)
	prev := ""
	for range 1000 {
		id := gen.New(prev)
		if !ids.Valid(id) || id != strings.ToLower(id) {
			t.Fatalf("%q is not a lowercase ULID", id)
		}
		if id <= prev {
			t.Fatalf("New(%s) = %s, not greater", prev, id)
		}
		prev = id
	}
}

func TestNewBumpsTimeWhenTheClockIsBehind(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	ahead := strings.ToLower(ulid.MustNew(ulid.Timestamp(now.Add(time.Hour)), ulid.DefaultEntropy()).String())
	id := idstest.NewSeeded(idstest.NewFakeClock(now), 1).New(ahead)
	if id <= ahead {
		t.Fatalf("New(%s) = %s with the clock an hour behind", ahead, id)
	}
	if got, want := ulid.MustParse(id).Time(), ulid.MustParse(ahead).Time()+1; got != want {
		t.Errorf("time = %d, want %d", got, want)
	}
}

func TestNewUsesTheClockWhenItIsAhead(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	before := idstest.NewSeeded(idstest.NewFakeClock(now.Add(-time.Hour)), 1).New("")
	id := idstest.NewSeeded(idstest.NewFakeClock(now), 2).New(before)
	if got := ulid.Time(ulid.MustParse(id).Time()); !got.Equal(now) {
		t.Errorf("time = %v, want %v", got, now)
	}
}

func TestValidRejectsUppercase(t *testing.T) {
	if ids.Valid("01KEAAK4X0RBG97TRYSN275HMF") || !ids.Valid("01keaak4x0rbg97trysn275hmf") {
		t.Error("Valid must accept only the lowercase form")
	}
}

func TestValidRefusesAnIDNoNewIDCouldFollow(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		valid    bool
	}{
		{"largest time", "7zzzzzzzzzzzzzzzzzzzzzzzzz", false},
		{"largest time, zero entropy", "7zzzzzzzzz0000000000000000", false},
		{"one millisecond below the largest", "7zzzzzzzzy0000000000000000", true},
		{"ordinary", "01ma42yv0x1v7m4w0pr79nwwe2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ids.Valid(tc.id); got != tc.valid {
				t.Fatalf("Valid(%q) = %v, want %v", tc.id, got, tc.valid)
			}
			if tc.valid {
				if next := ids.New().New(tc.id); next <= tc.id {
					t.Fatalf("New(%q) = %q, not greater", tc.id, next)
				}
			}
		})
	}
}

func TestTimeIsTheMintingMillisecond(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 123_000_000, time.UTC)
	got, err := ids.Time(idstest.NewSeeded(idstest.NewFakeClock(now), 1).New(""))
	if err != nil || !got.Equal(now) {
		t.Fatalf("Time = %s, %v; want %s", got, err, now)
	}
	if _, err := ids.Time("not-an-id"); err == nil {
		t.Fatal("Time accepted a non-id")
	}
}

func TestLastBoundsTheIDsOfItsMillisecond(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	last := ids.Last(now)
	if !ids.Valid(last) {
		t.Fatalf("Last = %q, not an id", last)
	}
	for range 100 {
		if id := idstest.NewSeeded(idstest.NewFakeClock(now), 1).New(""); id > last {
			t.Fatalf("%s minted at the same millisecond sorts above Last %s", id, last)
		}
		if id := ids.New().New(ids.Last(now)); id <= last {
			t.Fatalf("%s minted after it sorts below Last %s", id, last)
		}
	}
}

// Two generators on the real clock, minting in turn within one millisecond, give ids
// that sort in minting order: cards created by two commands in one process
// (TestInboxScrollsAndCuts) listed at random before.
func TestNewGeneratorsSortInMintingOrder(t *testing.T) {
	prev := ""
	for i := range 2000 {
		id := ids.New().New("")
		if id <= prev {
			t.Fatalf("id %d %s does not sort after %s", i, id, prev)
		}
		prev = id
	}
}
