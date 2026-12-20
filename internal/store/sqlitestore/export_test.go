package sqlitestore

import (
	"context"
	"testing"
)

// Pragmas reads settings of the connection s works on: another one has its own.
func Pragmas(t *testing.T, s *Store, names ...string) []string {
	t.Helper()
	db, err := s.open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	values := make([]string, len(names))
	for i, name := range names {
		if err := db.QueryRow("pragma " + name).Scan(&values[i]); err != nil {
			t.Fatal(err)
		}
	}
	return values
}

// Waiting is how many calls of Create wait for the next commit.
func Waiting(s *Store) int {
	s.writes.Lock()
	defer s.writes.Unlock()
	return len(s.writes.waiting)
}
