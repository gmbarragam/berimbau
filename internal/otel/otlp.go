package otel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DefaultEndpoint is where a collector or viewer on this machine takes OTLP/HTTP.
const DefaultEndpoint = "http://127.0.0.1:4318"

// sendTimeout bounds one POST, under a notifier's own timeout.
const sendTimeout = 5 * time.Second

// Loopback checks that endpoint names this machine, so the whole payload, which holds
// step, check, agent and host names, cannot leave it.
func Loopback(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("--endpoint %q is not an http URL", endpoint)
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("--endpoint %q is not this machine: use 127.0.0.1, ::1 or localhost", endpoint)
	}
	return nil
}

// Send posts spans to endpoint's /v1/traces. No spans, no request. A redirect is not
// followed. local skips the environment's proxies.
func Send(ctx context.Context, endpoint string, spans []Span, local bool) error {
	if len(spans) == 0 {
		return nil
	}
	body, err := Encode(spans)
	if err != nil {
		return err
	}
	to := strings.TrimSuffix(endpoint, "/")
	if !strings.HasSuffix(to, "/v1/traces") {
		to += "/v1/traces"
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if local {
		tr.Proxy = nil
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: sendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s answered %s", to, res.Status)
	}
	return nil
}

type keyValue struct {
	Key   string         `json:"key"`
	Value map[string]any `json:"value"`
}

type otlpSpan struct {
	TraceID      string     `json:"traceId"`
	SpanID       string     `json:"spanId"`
	ParentSpanID string     `json:"parentSpanId,omitempty"`
	Name         string     `json:"name"`
	Kind         int        `json:"kind"`
	Start        string     `json:"startTimeUnixNano"`
	End          string     `json:"endTimeUnixNano"`
	Attributes   []keyValue `json:"attributes"`
}

func attributes(a map[string]any) []keyValue {
	out := []keyValue{}
	for _, k := range slices.Sorted(maps.Keys(a)) {
		var v map[string]any
		switch x := a[k].(type) {
		case string:
			v = map[string]any{"stringValue": x}
		case int64:
			v = map[string]any{"intValue": strconv.FormatInt(x, 10)}
		case float64:
			v = map[string]any{"doubleValue": x}
		case bool:
			v = map[string]any{"boolValue": x}
		default:
			continue
		}
		out = append(out, keyValue{k, v})
	}
	return out
}

// Encode is the OTLP/HTTP JSON request body of spans.
func Encode(spans []Span) ([]byte, error) {
	list := make([]otlpSpan, len(spans))
	for i, s := range spans {
		list[i] = otlpSpan{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentID, Name: s.Name,
			Kind:  1, // internal
			Start: strconv.FormatInt(s.Start.UnixNano(), 10), End: strconv.FormatInt(s.End.UnixNano(), 10),
			Attributes: attributes(s.Attrs)}
	}
	return json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": attributes(map[string]any{"service.name": "berimbau"})},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "berimbau-otel"}, "spans": list}},
	}}})
}
