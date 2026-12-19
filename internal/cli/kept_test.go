package cli

import (
	"context"
	"errors"
	"testing"

	"berimbau/internal/config"
	"berimbau/internal/eventlog"
	"berimbau/internal/machine"
	"berimbau/internal/store"
	"berimbau/internal/store/aimemory"
	"berimbau/internal/store/filestore"
)

// CountReads makes every store kept from now on go through wrap, keeping its Stamp.
func CountReads(wrap func(store.Pages) store.Pages) (restore func()) {
	old := underKept
	underKept = func(p store.Pages) store.Pages { return store.Forward(wrap(p), p) }
	return func() { underKept = old }
}

// SetBelow makes every store kept from now on go through wrap, which keeps the optional
// methods of the store it is given that it wants kept (store.With).
func SetBelow(wrap func(store.Pages) store.Pages) (restore func()) {
	old := underKept
	underKept = wrap
	return func() { underKept = old }
}

// ForgetKept makes the next command open its store as a new process would.
func ForgetKept() {
	kept.Lock()
	defer kept.Unlock()
	clear(kept.stores)
}

// CountAsked makes every store kept from now on go through wrap above its page cache.
func CountAsked(wrap func(store.Pages) store.Pages) (restore func()) {
	old := overKept
	overKept = func(p store.Pages) store.Pages { return store.Forward(wrap(p), p) }
	return func() { overKept = old }
}

type unstamped struct{ store.Pages }

// TestWrappersKeepClosedCheck: every wrapper of the real chain shows the store's check
// when the store has one, and none when it has not.
func TestWrappersKeepClosedCheck(t *testing.T) {
	has := func(p store.Pages) bool { _, ok := p.(store.ClosedChecker); return ok }
	for name, wrap := range map[string]func(store.Pages) store.Pages{
		"Cached":      func(p store.Pages) store.Pages { return store.Cached(p, t.TempDir()) },
		"Waking":      machine.Wakes,
		"unavailable": asUnavailable,
		"Forward":     func(p store.Pages) store.Pages { return store.Forward(struct{ store.Pages }{p}, p) },
		"all":         func(p store.Pages) store.Pages { return store.Cached(machine.Wakes(asUnavailable(p)), t.TempDir()) },
	} {
		if has(wrap(unstamped{})) {
			t.Errorf("%s claims a check over a store without one", name)
		}
		if !has(wrap(&filestore.Store{Root: t.TempDir()})) {
			t.Errorf("%s hides the file store's check", name)
		}
		if !has(wrap(&aimemory.Store{})) {
			t.Errorf("%s hides ai-memory's check", name)
		}
	}
	_, _, err := asUnavailable(failingCheck{}).(store.ClosedChecker).ClosedCheck(context.Background(), "c", nil)
	if !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("a failed check = %v, want ErrUnavailable", err)
	}
}

type failingCheck struct{ store.Pages }

func (failingCheck) ClosedCheck(context.Context, string, []store.Summary) (string, bool, error) {
	return "", false, errors.New("disk gone")
}

type failingStamp struct{ store.Pages }

func (failingStamp) Stamp(context.Context) (string, bool, error) {
	return "", false, errors.New("disk gone")
}

// TestKeptStoreFollowsTheConfig: the same config keeps one store; another root, project
// or identity gets its own.
func TestKeptStoreFollowsTheConfig(t *testing.T) {
	root := t.TempDir()
	open := func(identity string, s config.Store) *eventlog.Memo {
		return cachedPages(root, &config.Config{Identity: identity, Store: s}, unstamped{}).memo
	}
	file := config.Store{Kind: "file", Root: "/a"}
	remote := config.Store{Kind: "ai-memory", URL: "http://store.invalid", Workspace: "w", Project: "p"}
	moved, project := file, remote
	moved.Root, project.Project = "/b", "q"
	first := open("github:ana", file)
	if open("github:ana", file) != first {
		t.Error("the same config opened a second store")
	}
	for name, got := range map[string]*eventlog.Memo{"root": open("github:ana", moved), "identity": open("github:bob", file)} {
		if got == first {
			t.Errorf("another %s got the earlier store", name)
		}
	}
	if open("github:ana", project) == open("github:ana", remote) {
		t.Error("another project got the earlier store")
	}
}

func TestWrappersForwardStampOnlyWhenPresent(t *testing.T) {
	for name, wrap := range map[string]func(store.Pages) store.Pages{
		"Cached":      func(p store.Pages) store.Pages { return store.Cached(p, t.TempDir()) },
		"Waking":      machine.Wakes,
		"unavailable": asUnavailable,
	} {
		if _, ok := wrap(unstamped{}).(store.Stamper); ok {
			t.Errorf("%s claims a Stamp over a store without one", name)
		}
		if _, ok := wrap(&filestore.Store{Root: t.TempDir()}).(store.Stamper); !ok {
			t.Errorf("%s hides the store's Stamp", name)
		}
	}
	for name, wrap := range map[string]func(store.Pages) store.Pages{
		"Cached":      func(p store.Pages) store.Pages { return store.Cached(p, t.TempDir()) },
		"Waking":      machine.Wakes,
		"unavailable": asUnavailable,
	} {
		if _, ok := store.ScopeOf(wrap(unstamped{})); ok {
			t.Errorf("%s claims a Scoper over a store without one", name)
		}
		if _, ok := store.ScopeOf(wrap(&filestore.Store{Root: t.TempDir()})); !ok {
			t.Errorf("%s hides the store's Scoper", name)
		}
	}
	_, _, err := asUnavailable(failingStamp{}).(store.Stamper).Stamp(context.Background())
	if !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("a failed Stamp = %v, want ErrUnavailable", err)
	}
}
