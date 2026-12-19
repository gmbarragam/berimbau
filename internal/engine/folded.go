package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// foldedCard is a card as the readers of folds see it: its id and its fold. They never
// ask for its records.
type foldedCard struct {
	ID   string
	Card state.Card
	// Records are the card's, or nil when it was not read: a closed card with nothing
	// newer than this engine, which no reader asks records of.
	Records []eventlog.Record
}

// FoldVersion names the fold the file of closed cards was made with: the identity of the
// running binary (its path, size and mtime) with the file's format. The fold is part of
// the binary, so no change to it can leave a stale fold in the file; every build and
// upgrade costs one full read. A binary that cannot be told gets a version of its own run.
var FoldVersion = sync.OnceValue(func() string { return versionOf(binaryID()) })

// binaryID is the path, size and mtime of the running binary.
func binaryID() string {
	if exe, err := os.Executable(); err == nil {
		if fi, err := os.Stat(exe); err == nil {
			return fmt.Sprintf("%s %d %d", exe, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return fmt.Sprintf("run %d %d", os.Getpid(), time.Now().UnixNano())
}

// versionOf is the hash of a binary's identity and the file's format.
func versionOf(id string) string {
	sum := sha256.Sum256([]byte(id + "\nformat " + strconv.Itoa(eventlog.ClosedFormat)))
	return hex.EncodeToString(sum[:8])
}

// closedFold is what the log's file of closed cards needs of the fold: a card is kept
// when it is closed and nothing newer than this engine is in it, since its readers then
// ask for records.
func closedFold() eventlog.Fold {
	return eventlog.Fold{Version: FoldVersion(), Closed: func(h eventlog.History) (json.RawMessage, bool) {
		c := state.Fold(h)
		if c.Phase != state.Closed || c.NewerEvent != "" {
			return nil, false
		}
		b, err := json.Marshal(c)
		return b, err == nil
	}}
}

// foldedSnapshot is the board's history and the fold of every card, in id order. A closed
// card whose entry in the Log's Closed file the store vouches for is not read.
func foldedSnapshot(ctx context.Context, l *eventlog.Log, memo *eventlog.Memo) (eventlog.History, []foldedCard, error) {
	snap, err := l.SnapshotFolded(ctx, closedFold())
	if err != nil {
		return eventlog.History{}, nil, err
	}
	cards := make([]foldedCard, len(snap.Cards))
	for i, fc := range snap.Cards {
		cards[i].ID = fc.Card
		if fc.Cached != nil {
			if err := json.Unmarshal(fc.Cached, &cards[i].Card); err == nil {
				continue
			}
			// A stored fold that does not decode: read the card.
			h, err := l.Load(ctx, fc.Card)
			if err != nil {
				return eventlog.History{}, nil, err
			}
			fc.History = h
		}
		h := fc.History
		cards[i].Records = h.Records
		cards[i].Card = memo.Derived(h, func() any { return state.Fold(h) }).(state.Card)
	}
	return snap.Board, cards, nil
}
