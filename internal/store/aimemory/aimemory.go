// Package aimemory is store.Pages on an ai-memory server (3.2.3): writes are the MCP
// tool memory_write_page over POST /mcp, reads are the /api/v1 JSON routes, which the
// server mounts with --enable-api. Each method says which call it makes.
package aimemory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"berimbau/internal/store"
)

// Store writes as the user behind Key: the server stamps that user as the author of
// every version. The root token writes versions with no author.
type Store struct {
	URL                string // base URL, e.g. http://127.0.0.1:49374
	Workspace, Project string // the board's scope on the server
	Key                string // bearer token: a person's aim_ key
	PageSize           int    // rows per Changed batch, 1–100; 0 means 100
}

var _ store.Pages = (*Store)(nil)

var client = &http.Client{Timeout: 30 * time.Second}

// ReadKey reads a person's key from file. It refuses anything but an aim_ key: the
// root token writes pages with no author, and the fold needs one.
//
// The username must be the person's GitHub login, without "github:". On a server,
// root makes the user with POST /admin/human-users {"username"} and the key with
// POST /admin/api-credentials {"username", "label"}, which returns the aim_ token
// once; a server run with --enable-self-service-keys lets people issue their own.
// Keys need [auth].token_pepper, which `ai-memory init` writes. Projects are open by
// default, so a new user can write to a new board with no grant.
func ReadKey(file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("aimemory: key: %w", err)
	}
	key := strings.TrimSpace(string(data))
	if !strings.HasPrefix(key, "aim_") {
		return "", fmt.Errorf("aimemory: key in %s is not a personal aim_ key; the root token writes pages with no author", file)
	}
	return key, nil
}

// writeArgs are the memory_write_page arguments berimbau sets.
type writeArgs struct {
	Workspace  string   `json:"workspace"`
	Project    string   `json:"project"`
	Path       string   `json:"path"`
	Body       string   `json:"body"`
	Kind       string   `json:"kind,omitempty"`
	Abstract   string   `json:"abstract,omitempty"`
	Tier       string   `json:"tier,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Pinned     bool     `json:"pinned"`
	CreateOnly bool     `json:"create_only"`
}

func (s *Store) Create(ctx context.Context, p store.NewPage) error {
	return s.call(ctx, "memory_write_page", writeArgs{
		Workspace: s.Workspace, Project: s.Project, Path: p.Path, Body: p.Body, Kind: p.Kind,
		Abstract: p.Abstract, Tier: p.Tier, Tags: p.Tags, Pinned: p.Pinned, CreateOnly: true,
	})
}

// row is a row of GET /pages and GET /recent.
type row struct {
	Path      string    `json:"path"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Tier      string    `json:"tier"`
	UpdatedAt time.Time `json:"updated_at"`
}

func summaries(rows []row) []store.Summary {
	out := make([]store.Summary, len(rows))
	for i, r := range rows {
		out[i] = store.Summary{Path: r.Path, Title: r.Title, Kind: r.Kind, Tier: r.Tier, UpdatedAt: r.UpdatedAt}
	}
	return out
}

// List is GET /pages: the latest versions sorted by path (SQLite byte order, which is
// strings.Compare's), with no pagination and expired pages hidden. A board with no page yet has
// no project on the server, and the 404 that says so is an empty list.
func (s *Store) List(ctx context.Context) ([]store.Summary, error) {
	var rows []row
	err := s.get(ctx, s.api("pages"), &rows)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return summaries(rows), err
}

var _ store.ClosedChecker = (*Store)(nil)

// ClosedCheck is made of the card's rows from the List already made: every path and
// UpdatedAt. It asks the server nothing.
func (s *Store) ClosedCheck(_ context.Context, _ string, rows []store.Summary) (string, bool, error) {
	return store.RowsCheck(rows), true, nil
}

type author struct {
	Username string `json:"username"`
}

func (a *author) name() string {
	if a == nil {
		return ""
	}
	return a.Username
}

// Latest is GET /pages/{path}. Its created_at is the first version's; supersedes is
// the path of the version this one replaced, null for a page with one version.
func (s *Store) Latest(ctx context.Context, path string) (store.Version, error) {
	var p struct {
		ID         string    `json:"id"`
		Path       string    `json:"path"`
		Title      string    `json:"title"`
		Kind       string    `json:"kind"`
		Tier       string    `json:"tier"`
		Pinned     bool      `json:"pinned"`
		CreatedAt  time.Time `json:"created_at"`
		UpdatedAt  time.Time `json:"updated_at"`
		Supersedes *string   `json:"supersedes"`
		Body       string    `json:"body_markdown"`
		Author     *author   `json:"author"`
	}
	if err := s.get(ctx, s.api("pages", path), &p); err != nil {
		return store.Version{}, err
	}
	return store.Version{
		ID: p.ID, Path: p.Path, Title: p.Title, Kind: p.Kind, Tier: p.Tier, Body: p.Body, Pinned: p.Pinned,
		Supersedes: deref(p.Supersedes), Author: p.Author.name(), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// history is GET /history/{path}: the versions, newest first, and a diff.
type history struct {
	Total    int              `json:"total"`
	Versions []historyVersion `json:"versions"`
	Diff     diff             `json:"diff"`
}

type historyVersion struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Tier      string    `json:"tier"`
	CreatedAt time.Time `json:"created_at"`
	BodyChars int       `json:"body_chars"`
	Author    *author   `json:"author"`
}

type diff struct {
	From *struct{} `json:"from"`
	To   struct {
		ID string `json:"id"`
	} `json:"to"`
	Status    string `json:"status"` // same | changed | too_large
	Truncated bool   `json:"truncated"`
	Hunks     []struct {
		Lines []struct {
			Op   string `json:"op"`
			Text string `json:"text"`
		} `json:"lines"`
	} `json:"hunks"`
}

// body rebuilds the "to" side of a diff from nothing: every line is an addition. The
// diff drops line endings, so the body must be chars long once the lines are joined,
// with or without a final newline; anything else was lost. One case reads wrong: a
// body with no final newline and one "\r\n" comes back as "\n" in both places. Every
// page.Encode body ends with a newline, so that body is not berimbau's.
func (d diff) body(id string, chars int) (string, bool) {
	if d.From != nil || d.To.ID != id || d.Truncated || d.Status != "changed" && d.Status != "same" {
		return "", false
	}
	var lines []string
	for _, h := range d.Hunks {
		for _, l := range h.Lines {
			if l.Op != "+" {
				return "", false
			}
			lines = append(lines, l.Text)
		}
	}
	body := strings.Join(lines, "\n")
	switch utf8.RuneCountInString(body) {
	case chars:
		return body, true
	case chars - 1:
		return body + "\n", true
	}
	return "", false
}

// First reads the oldest version from /history: its metadata from the version list,
// its body from the diff of that version against nothing (the server has no route that
// returns an old body). A diff the server refuses (status too_large: over 1,000 lines
// or 512 KiB) or cuts (truncated: over 2,000 output lines) is store.ErrUnrecoverable. /history carries no kind or pinned per version, so those
// are the latest version's; nothing reads them from First.
//
// The server orders versions by created_at, which is its wall clock: when the clock
// steps back, a later version can list as the oldest. So the oldest is the version
// whose diff replaced nothing (from is null); First tries the candidates oldest
// first by created_at, then id, and takes the first such diff.
func (s *Store) First(ctx context.Context, path string) (store.Version, error) {
	latest, err := s.Latest(ctx, path)
	if err != nil {
		return store.Version{}, err
	}
	var h history
	err = s.get(ctx, s.api("history", path)+"?limit=200", &h)
	if err == nil && h.Total > len(h.Versions) {
		const tail = 20
		err = s.get(ctx, s.api("history", path)+"?limit="+strconv.Itoa(tail)+"&offset="+strconv.Itoa(max(h.Total-tail, 0)), &h)
	}
	if err != nil {
		return store.Version{}, err
	}
	if len(h.Versions) == 0 {
		return store.Version{}, fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	vs := slices.Clone(h.Versions)
	slices.SortStableFunc(vs, func(a, b historyVersion) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	for _, v := range vs {
		var d history
		if err := s.get(ctx, s.api("history", path)+"?limit=1&to="+url.QueryEscape(v.ID), &d); err != nil {
			return store.Version{}, err
		}
		if d.Diff.From != nil {
			continue // v replaced a version: not the oldest
		}
		body, ok := d.Diff.body(v.ID, v.BodyChars)
		if !ok {
			return store.Version{}, fmt.Errorf("%w: %s: /history cannot rebuild version %s (diff %s, truncated %v)",
				store.ErrUnrecoverable, path, v.ID, d.Diff.Status, d.Diff.Truncated)
		}
		return store.Version{
			ID: v.ID, Path: path, Title: v.Title, Kind: latest.Kind, Tier: v.Tier, Body: body, Pinned: latest.Pinned,
			Author: v.Author.name(), CreatedAt: v.CreatedAt, UpdatedAt: v.CreatedAt,
		}, nil
	}
	return store.Version{}, fmt.Errorf("%w: %s: /history lists no version that replaced nothing", store.ErrUnrecoverable, path)
}

var epoch = time.Unix(0, 0).UTC()

// Changed is GET /recent?updated_since=…, then ?cursor=… for the next batches. The
// cursor is the server's own; it carries since. /recent returns rows strictly after
// updated_since at microsecond precision, so asking for one nanosecond earlier gives
// the rows at or after since. The server clamps limit to 1–100 and defaults to 10.
func (s *Store) Changed(ctx context.Context, since time.Time, cursor string) ([]store.Summary, string, error) {
	q := url.Values{"limit": {strconv.Itoa(cmp.Or(s.PageSize, 100))}}
	if cursor != "" {
		q.Set("cursor", cursor)
	} else {
		if since.Before(epoch) {
			since = epoch
		}
		q.Set("updated_since", since.Add(-time.Nanosecond).UTC().Format(time.RFC3339Nano))
	}
	var r struct {
		Pages      []row   `json:"pages"`
		NextCursor *string `json:"next_cursor"`
	}
	err := s.get(ctx, s.api("recent")+"?"+q.Encode(), &r)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", nil
	}
	return summaries(r.Pages), deref(r.NextCursor), err
}

// api is the URL of a project route, with each segment of the page path escaped.
func (s *Store) api(route string, path ...string) string {
	u := s.URL + "/api/v1/workspaces/" + url.PathEscape(s.Workspace) + "/projects/" + url.PathEscape(s.Project) + "/" + route
	for _, p := range path {
		for seg := range strings.SplitSeq(p, "/") {
			u += "/" + url.PathEscape(seg)
		}
	}
	return u
}

func (s *Store) get(ctx context.Context, u string, out any) error {
	return s.do(ctx, http.MethodGet, u, nil, out)
}

// call runs an MCP tool over the stateless POST /mcp: one JSON-RPC request, no
// initialize. The server answers a create_only write on a taken path with
// reason precondition_failed, which is store.ErrExists.
//
// The server 3.2.3 has a race when writers create files in a directory it has just
// made: the loser of the mkdir answers -32603 "File exists (os error 17)" before it
// writes anything (measured: 4 to 9 of 100 creates on distinct paths, and the pages
// are absent from /pages). Nothing was stored, so the same create_only request is
// sent again, up to maxAttempts times; if another writer took the path meanwhile the
// retry answers precondition_failed, which is store.ErrExists, so the launch claim
// still has exactly one winner. No other error is retried.
func (s *Store) call(ctx context.Context, tool string, args any) error {
	var err error
	for attempt := range maxAttempts {
		if err = s.callOnce(ctx, tool, args); !errors.Is(err, errServerRace) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", store.ErrUnavailable, ctx.Err())
		case <-time.After(time.Duration(attempt+1) * 20 * time.Millisecond):
		}
	}
	return err
}

const maxAttempts = 6

// errServerRace is the server's lost mkdir race: see call.
var errServerRace = errors.New("aimemory: server lost a directory race")

func (s *Store) callOnce(ctx context.Context, tool string, args any) error {
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	if err != nil {
		return err
	}
	var resp struct {
		Error *struct {
			Message string `json:"message"`
			Data    struct {
				Reason string `json:"reason"`
			} `json:"data"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := s.do(ctx, http.MethodPost, s.URL+"/mcp", req, &resp); err != nil {
		return err
	}
	switch {
	case resp.Error != nil && resp.Error.Data.Reason == "precondition_failed":
		return fmt.Errorf("%w: %s", store.ErrExists, resp.Error.Message)
	case resp.Error != nil && tool == "memory_write_page" && strings.Contains(resp.Error.Message, "File exists (os error 17)"):
		return fmt.Errorf("%w: %s", errServerRace, resp.Error.Message)
	case resp.Error != nil:
		return fmt.Errorf("aimemory: %s: %s", tool, resp.Error.Message)
	case resp.Result.IsError:
		var text []string
		for _, c := range resp.Result.Content {
			text = append(text, c.Text)
		}
		return fmt.Errorf("aimemory: %s: %s", tool, strings.Join(text, " "))
	}
	return nil
}

// do sends one request and decodes the JSON answer into out. A 404 with a JSON error
// (no such workspace, project or page) is store.ErrNotFound. Every other failure to
// get a 200 answer, the server's refusal of the key included, is store.ErrUnavailable:
// the board stops advancing and nothing is lost.
func (s *Store) do(ctx context.Context, method, u string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Key)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", store.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %w", store.ErrUnavailable, method, u, err)
	}
	var apiErr struct {
		Error string `json:"error"`
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && json.Unmarshal(data, &apiErr) == nil && apiErr.Error != "":
		return fmt.Errorf("%w: %s", store.ErrNotFound, apiErr.Error)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s %s: 404 with no answer from the API; does the server run with --enable-api?",
			store.ErrUnavailable, method, u)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: %s %s: %s: %s", store.ErrUnavailable, method, u, resp.Status, excerpt(data))
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", store.ErrUnavailable, method, u, err)
	}
	return nil
}

func excerpt(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
