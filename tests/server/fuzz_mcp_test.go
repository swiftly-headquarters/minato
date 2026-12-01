package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/swiftly-headquarters/minato/server"
)

type fzPet struct {
	Name string `json:"name" minLength:"2"`
}

type fzPetIn struct {
	ID int64 `path:"id" minimum:"1"`
}

type fzPetOut struct{ Body fzPet }

type fzPetCreateIn struct{ Body fzPet }

func fzPetGet(_ context.Context, in *fzPetIn) (*fzPetOut, error) {
	if in.ID == 404 {
		return nil, server.Error404("no such pet")
	}
	return &fzPetOut{Body: fzPet{Name: "rex"}}, nil
}

// fzMCPAPI exposes a read tool, a write tool with a body, and a route that is not a tool.
func fzMCPAPI(session time.Duration) *server.API {
	api := server.New("pets", "1.0.0")
	api.MCPSessionTTL = session
	server.Get(api, "/pets/{id}", fzPetGet, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP = "getPet", "Get a pet", true
	})
	server.Post(api, "/pets", func(_ context.Context, in *fzPetCreateIn) (*fzPetOut, error) {
		return &fzPetOut{Body: in.Body}, nil
	}, func(o *server.Operation) { o.OperationID, o.MCP = "createPet", true })
	server.Delete(api, "/pets/{id}", func(_ context.Context, _ *fzPetIn) (*struct{}, error) { return nil, nil },
		func(o *server.Operation) { o.OperationID = "deletePet" })
	return api
}

// fzMCPReply checks one JSON-RPC 2.0 reply: a version, an id, and exactly one of result or error.
func fzMCPReply(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("reply is not an object: %s", raw)
	}
	_, hasResult := m["result"]
	_, hasError := m["error"]
	if string(m["jsonrpc"]) != `"2.0"` || hasResult == hasError {
		t.Fatalf("not a JSON-RPC reply: %s", raw)
	}
	if _, ok := m["id"]; !ok {
		t.Fatalf("reply without an id: %s", raw)
	}
}

// FuzzMCPMessages sends arbitrary bodies and Origin headers to the MCP endpoint. Origins from another host must
// be refused, and every answer must be JSON-RPC: a single reply, a batch of replies, or nothing (202).
func FuzzMCPMessages(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`), "")
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), "")
	f.Add([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), "")
	f.Add([]byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"x"}]`), "")
	f.Add([]byte(`[]`), "")
	f.Add([]byte(`{"jsonrpc":"2.0","id":2,"method":"nope"}`), "https://"+fzHost)
	f.Add([]byte(`{"id":3,"method":"ping"}`), "https://evil.example")
	f.Add([]byte(`{bad`), "null")
	f.Add([]byte(`{"jsonrpc":"2.0","id":{},"method":"ping"}`), "%zz")
	api := fzMCPAPI(0)
	f.Fuzz(func(t *testing.T, body []byte, origin string) {
		var hdr []string
		if origin != "" {
			hdr = []string{"Origin", origin}
		}
		rec := fzDo(api, "POST", "/mcp", body, hdr...)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		if origin != "" {
			u, err := url.Parse(origin)
			foreign := err != nil || u.Host != fzHost
			if foreign != (rec.Code == 403) {
				t.Fatalf("Origin %q gave %d, want refused=%v", origin, rec.Code, foreign)
			}
		}
		switch rec.Code {
		case 202, 403:
			if rec.Code == 202 && rec.Body.Len() != 0 {
				t.Fatalf("202 with a body: %s", rec.Body)
			}
		case 200:
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("reply Content-Type %q", ct)
			}
			var replies []json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &replies); err == nil {
				for _, r := range replies {
					fzMCPReply(t, r)
				}
				return
			}
			fzMCPReply(t, rec.Body.Bytes())
		default:
			t.Fatalf("status %d for %q: %s", rec.Code, body, rec.Body)
		}
	})
}

// FuzzMCPToolCall calls the tools with arbitrary names and arguments. A result has content, and either an
// error flag or structured content.
func FuzzMCPToolCall(f *testing.F) {
	f.Add("getPet", `{"id":7}`)
	f.Add("getPet", `{"id":404}`)
	f.Add("getPet", `{}`)
	f.Add("getPet", `{"id":"7"}`)
	f.Add("getPet", `[1]`)
	f.Add("createPet", `{"body":{"name":"x"}}`)
	f.Add("createPet", `{"body":{"name":"ok"}}`)
	f.Add("createPet", `{"body":null}`)
	f.Add("deletePet", `{}`)
	f.Add("getPet", ``)
	api := fzMCPAPI(0)
	f.Fuzz(func(t *testing.T, name, args string) {
		nameJSON, _ := json.Marshal(name)
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%s,"arguments":%s}}`, nameJSON, args)
		rec := fzDo(api, "POST", "/mcp", []byte(body))
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		if rec.Code != 200 {
			t.Fatalf("status %d for a tool call", rec.Code)
		}
		fzMCPReply(t, rec.Body.Bytes())
		var m struct {
			Result *struct {
				Content           []json.RawMessage `json:"content"`
				IsError           bool              `json:"isError"`
				StructuredContent map[string]any    `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("reply: %v", err)
		}
		if m.Result == nil {
			return // an error reply, already checked as JSON-RPC
		}
		if m.Result.Content == nil {
			t.Fatalf("a tool result without content: %s", rec.Body)
		}
		if !m.Result.IsError && m.Result.StructuredContent == nil {
			t.Fatalf("a successful tool result without structured content: %s", rec.Body)
		}
	})
}

// FuzzMCPSession checks the session header. Without it the answer is 400, with an unknown one 404, and only the
// id that initialize returned is accepted.
func FuzzMCPSession(f *testing.F) {
	f.Add("")
	f.Add("x")
	f.Add("0000")
	f.Add(" ")
	f.Add("a,b")
	api := fzMCPAPI(time.Hour)
	first := fzDo(api, "POST", "/mcp", []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	sid := first.Header().Get("Mcp-Session-Id")
	if sid == "" {
		f.Fatalf("initialize opened no session: %d %s", first.Code, first.Body)
	}
	f.Fuzz(func(t *testing.T, header string) {
		rec := fzDo(api, "POST", "/mcp", []byte(`{"jsonrpc":"2.0","id":2,"method":"ping"}`), "Mcp-Session-Id", header)
		if rec == nil {
			return
		}
		want := 200
		switch {
		case header == "":
			want = 400
		case header != sid:
			want = 404
		}
		if rec.Code != want {
			t.Fatalf("session %q gave %d, want %d", header, rec.Code, want)
		}
	})
}
