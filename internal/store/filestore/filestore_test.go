package filestore_test

import (
	"testing"

	"berimbau/internal/page"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/filestore/filestoretest"
	"berimbau/internal/store/storetest"
)

func TestConformance(t *testing.T) {
	storetest.Run(t, storetest.Harness{
		NewBacking: func(t *testing.T) string { return t.TempDir() },
		Open: func(root, author string) store.Pages {
			return &filestoretest.Store{Store: &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: author, Scrub: page.Scrub, PageSize: 2}}
		},
		Authors: [2]string{"alice", "bob"},
	})
}
