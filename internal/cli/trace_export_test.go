package cli

import (
	"context"
	"testing"

	"berimbau/internal/config"
	"berimbau/internal/spantrace"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

// ForgetKept drops the cached stores, as a new process starts with none.
func ForgetKept() {
	kept.Lock()
	kept.stores = map[string]keptStore{}
	kept.Unlock()
}

// TestCachedPagesKeepStamperAndScoper: the traced store, with recording on or off, offers
// what the store under it does.
func TestCachedPagesKeepStamperAndScoper(t *testing.T) {
	for _, recording := range []bool{false, true} {
		dir := ""
		if recording {
			dir = t.TempDir()
		}
		t.Setenv("BERIMBAU_TRACE", dir)
		spantrace.Reset()
		t.Cleanup(spantrace.Reset)
		cfg := &config.Config{Identity: "github:ana", Store: config.Store{Kind: "file", Root: t.TempDir()}}
		root := t.TempDir()
		k := cachedPages(root, cfg, asUnavailable(&filestore.Store{Root: cfg.Store.Root}))
		if _, ok := k.pages.(store.Stamper); !ok {
			t.Errorf("recording %v: no Stamper", recording)
		}
		sc, ok := store.ScopeOf(k.pages)
		if !ok {
			t.Fatalf("recording %v: no Scoper", recording)
		}
		if _, err := sc.Names(context.Background(), "cards/"); err != nil {
			t.Errorf("recording %v: Names: %v", recording, err)
		}
		bare := cachedPages(t.TempDir(), cfg, struct{ store.Pages }{})
		if _, ok := store.ScopeOf(bare.pages); ok {
			t.Errorf("recording %v: a Scoper over a store without one", recording)
		}
		if _, ok := bare.pages.(store.Stamper); ok {
			t.Errorf("recording %v: a Stamper over a store without one", recording)
		}
	}
}
