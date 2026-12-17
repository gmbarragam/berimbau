// Command berimbau-otel sends a board's cards to a trace viewer as OpenTelemetry
// spans. berimbau runs it as a [[notifier]]; see docs/otel.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"berimbau/internal/cli"
	"berimbau/internal/eventlog"
	"berimbau/internal/otel"
)

const usage = `usage: berimbau-otel notify [--endpoint URL] [--remote URL]
       berimbau-otel replay [--card ID] [--endpoint URL] [--remote URL]

notify  reads a notifier payload on stdin and posts the spans its event closes
replay  posts every closed span of the board in BERIMBAU_PROJECT or the current
        directory; it writes nothing
--endpoint  a viewer on this machine, default ` + otel.DefaultEndpoint + `
--remote    also send here, without any name or text; off without it
See docs/otel.md.
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "berimbau-otel:", err)
		os.Exit(1)
	}
}

type destinations struct{ endpoint, remote string }

func run(ctx context.Context, args []string, stdin io.Reader) error {
	to, card, err := parse(args)
	if err != nil {
		return err
	}
	if args[0] == "notify" {
		return notify(ctx, to, stdin)
	}
	return replay(ctx, to, card)
}

// parse is the command line: where to send, and replay's --card.
func parse(args []string) (to destinations, card string, err error) {
	if len(args) == 0 || args[0] != "notify" && args[0] != "replay" {
		return to, "", errors.New(usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.StringVar(&to.endpoint, "endpoint", otel.DefaultEndpoint, "a viewer on this machine")
	fs.StringVar(&to.remote, "remote", "", "also send the allowlisted spans to this URL")
	if args[0] == "replay" {
		fs.StringVar(&card, "card", "", "one card, by id or a prefix of one")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return to, "", err
	}
	if fs.NArg() > 0 {
		return to, "", fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := otel.Loopback(to.endpoint); err != nil {
		return to, "", err
	}
	if u, err := url.Parse(to.remote); to.remote != "" && (err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "") {
		return to, "", fmt.Errorf("--remote %q is not an http URL", to.remote)
	}
	return to, card, nil
}

func notify(ctx context.Context, to destinations, stdin io.Reader) error {
	var p struct {
		Board string `json:"board"`
		Card  *struct {
			ID string `json:"id"`
		} `json:"card"`
		Event struct {
			ID string `json:"id"`
		} `json:"event"`
	}
	if err := json.NewDecoder(stdin).Decode(&p); err != nil {
		return fmt.Errorf("stdin is not a notifier payload: %w", err)
	}
	if p.Event.ID == "" || p.Board == "" {
		return errors.New("stdin is not a notifier payload: no board or event")
	}
	if p.Card == nil {
		return nil // a board event
	}
	root, log, err := cli.ReadOnlyLog(p.Board)
	if err != nil {
		return err
	}
	h, err := log.Load(ctx, p.Card.ID)
	if err != nil {
		return err
	}
	if len(h.Records) == 0 {
		return fmt.Errorf("no card %q", p.Card.ID)
	}
	var closed []otel.Span
	for _, s := range source(root).Spans(h) {
		if s.Closer == p.Event.ID {
			closed = append(closed, s)
		}
	}
	return send(ctx, to, closed)
}

func replay(ctx context.Context, to destinations, card string) error {
	root, log, err := cli.ReadOnlyLog(os.Getenv("BERIMBAU_PROJECT"))
	if err != nil {
		return err
	}
	var cards []eventlog.History
	if card != "" {
		id, err := log.Resolve(ctx, card)
		if err != nil {
			return err
		}
		h, err := log.Load(ctx, id)
		if err != nil {
			return err
		}
		cards = []eventlog.History{h}
	} else if cards, err = log.LoadAll(ctx); err != nil {
		return err
	}
	// One request a card, so a large board does not make one large request.
	total := 0
	for _, h := range cards {
		spans := latest(source(root).Spans(h))
		if err := send(ctx, to, spans); err != nil {
			return fmt.Errorf("card %s: %w", h.Card, err)
		}
		total += len(spans)
	}
	fmt.Printf("sent %d spans of %d cards\n", total, len(cards))
	return nil
}

// latest keeps the last span of each id: a reopened card's span grows.
func latest(spans []otel.Span) []otel.Span {
	at := map[string]int{}
	var out []otel.Span
	for _, s := range spans {
		if i, ok := at[s.SpanID]; ok {
			out[i] = s
			continue
		}
		at[s.SpanID] = len(out)
		out = append(out, s)
	}
	return out
}

func source(root string) otel.Source {
	return otel.Source{Board: root, Runs: filepath.Join(root, ".berimbau", "runs")}
}

func send(ctx context.Context, to destinations, spans []otel.Span) error {
	err := otel.Send(ctx, to.endpoint, spans, true)
	if to.remote != "" {
		err = errors.Join(err, otel.Send(ctx, to.remote, otel.Remote(spans), false))
	}
	return err
}
