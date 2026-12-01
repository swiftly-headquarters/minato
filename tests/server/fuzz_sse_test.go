package server_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/swiftly-headquarters/minato/server"
)

type fzSSEIn struct {
	ID    string `query:"id"`
	Event string `query:"event"`
	Data  string `query:"data"`
}

type fzSSEOut struct{ Body server.SSE }

type fzEvent struct{ id, typ, data string }

// fzParseSSE reads a text/event-stream as a browser does (WHATWG HTML, "event stream interpretation"), for the
// fields the server writes: id, event, data, comments and blank lines.
func fzParseSSE(b string) []fzEvent {
	var out []fzEvent
	var lastID, typ string
	var data strings.Builder
	for _, line := range strings.Split(b, "\n") {
		if line == "" {
			if data.Len() > 0 {
				out = append(out, fzEvent{id: lastID, typ: fzOr(typ, "message"), data: strings.TrimSuffix(data.String(), "\n")})
			}
			typ = ""
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, _ := strings.Cut(line, ":")
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "id":
			lastID = val
		case "event":
			typ = val
		case "data":
			data.WriteString(val + "\n")
		}
	}
	return out
}

// FuzzSSEEvents sends one event with fuzzed id, event name and data. A browser must read back the same event,
// with CR and CRLF in the data read as line breaks. An id or event name that breaks a line must not be sent.
func FuzzSSEEvents(f *testing.F) {
	f.Add("1", "tick", "hello")
	f.Add("", "", "")
	f.Add("a b", "x:y", "line1\nline2\r\nline3\rend")
	f.Add("", "", "trailing\n")
	f.Add("bad\nid", "", "x")
	f.Add("", "bad\revent", "x")
	f.Add(" lead", " sp", "  two  spaces")
	f.Add("", "", ":colon at start")
	f.Add("", "", "\n\n")
	api := server.New("fuzz", "1")
	server.Get(api, "/events", func(_ context.Context, in *fzSSEIn) (*fzSSEOut, error) {
		return &fzSSEOut{Body: func(ctx context.Context, send func(server.SSEEvent) error) error {
			return send(server.SSEEvent{ID: in.ID, Event: in.Event, Data: in.Data})
		}}, nil
	})
	normalize := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	f.Fuzz(func(t *testing.T, id, event, data string) {
		if strings.ContainsRune(id, 0) {
			return // browsers ignore an id with NUL, a client rule rather than a server one
		}
		q := url.Values{"id": {id}, "event": {event}, "data": {data}}
		rec := fzDo(api, "GET", "/events?"+q.Encode(), nil)
		if rec == nil {
			return
		}
		if !utf8.ValidString(id) || !utf8.ValidString(event) || !utf8.ValidString(data) {
			if rec.Code != 422 {
				t.Fatalf("invalid UTF-8 in a parameter must be refused, got %d", rec.Code)
			}
			return
		}
		fzNoServerError(t, rec)
		if rec.Code != 200 {
			t.Fatalf("an event stream answers 200 before its first event, got %d", rec.Code)
		}
		events := fzParseSSE(rec.Body.String())
		if strings.ContainsAny(id+event, "\r\n") {
			if len(events) != 0 {
				t.Fatalf("an event whose id or name breaks a line was sent: %+v", events)
			}
			return
		}
		want := fzEvent{id: id, typ: fzOr(event, "message"), data: normalize.Replace(data)}
		if len(events) != 1 || events[0] != want {
			t.Fatalf("sent %+v, want %+v", events, want)
		}
	})
}
