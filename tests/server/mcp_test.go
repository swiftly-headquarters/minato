package server_test

import (
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/swiftly-headquarters/minato/server"
)

type mcpPet struct {
	Name string `json:"name" minLength:"2"`
}

type mcpGetIn struct {
	ID int64 `path:"id"`
}

type mcpPetOut struct {
	Body mcpPet
}

type mcpCreateIn struct {
	Body mcpPet
}

func mcpAPI(t *testing.T) *server.API {
	t.Helper()
	api := server.New("pets", "1.0.0")
	server.Register(api, server.Operation{Method: "GET", Path: "/pets/{id}", OperationID: "getPet", Summary: "Get a pet", MCP: true},
		func(ctx context.Context, in *mcpGetIn) (*mcpPetOut, error) {
			if in.ID == 404 {
				return nil, server.NewError(http.StatusNotFound, "no such pet")
			}
			return &mcpPetOut{Body: mcpPet{Name: "rex"}}, nil
		})
	server.Register(api, server.Operation{Method: "POST", Path: "/pets", OperationID: "createPet", MCP: true},
		func(ctx context.Context, in *mcpCreateIn) (*mcpPetOut, error) { return &mcpPetOut{Body: in.Body}, nil })
	server.Register(api, server.Operation{Method: "DELETE", Path: "/pets/{id}", OperationID: "deletePet"},
		func(ctx context.Context, in *mcpGetIn) (*struct{}, error) { return nil, nil })
	return api
}

func mcpRaw(api *server.API, method, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec
}

func mcpCall(t *testing.T, api *server.API, body string, hdr ...string) (int, map[string]any) {
	t.Helper()
	rec := mcpRaw(api, "POST", body, hdr...)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

const mcpPing = `{"jsonrpc":"2.0","id":1,"method":"ping"}`

func TestMCPOutputSchema(t *testing.T) {
	_, out := mcpCall(t, mcpAPI(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		props := tool.(map[string]any)["outputSchema"].(map[string]any)["properties"].(map[string]any)
		if props["body"] == nil {
			t.Fatalf("outputSchema of %v has no body: %v", tool.(map[string]any)["name"], props)
		}
	}
}

func TestMCPBatch(t *testing.T) {
	api := mcpAPI(t)
	rec := mcpRaw(api, "POST", `[`+mcpPing+`,{"jsonrpc":"2.0","method":"notifications/initialized"},
		{"jsonrpc":"2.0","id":"b","method":"tools/call","params":{"name":"getPet","arguments":{"id":7}}},
		{"jsonrpc":"2.0","id":3,"method":"initialize"}]`)
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out) != 3 {
		t.Fatalf("want 3 replies (the notification has none): %v %s", err, rec.Body)
	}
	if out[0]["id"] != float64(1) || out[1]["id"] != "b" || out[1]["result"].(map[string]any)["isError"] != nil {
		t.Fatalf("replies out of order or failed: %s", rec.Body)
	}
	if out[2]["error"].(map[string]any)["code"] != float64(-32600) {
		t.Fatalf("initialize in a batch must be refused: %s", rec.Body)
	}

	if rec := mcpRaw(api, "POST", `[{"jsonrpc":"2.0","method":"notifications/initialized"}]`); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("a batch of notifications is 202 and empty, got %d %s", rec.Code, rec.Body)
	}
	for name, body := range map[string]string{"empty": `[]`, "too big": `[` + strings.Repeat(mcpPing+",", 100) + mcpPing + `]`} {
		if _, out := mcpCall(t, api, body); out["error"].(map[string]any)["code"] != float64(-32600) {
			t.Fatalf("%s batch: %v", name, out)
		}
	}
}

func TestMCPSessions(t *testing.T) {
	api := mcpAPI(t)
	if rec := mcpRaw(api, "POST", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`); rec.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("sessions are off by default")
	}
	if rec := mcpRaw(api, "DELETE", ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("DELETE without sessions: %d %v", rec.Code, rec.Header())
	}

	api.MCPSessionTTL = 100 * time.Millisecond
	sid := mcpRaw(api, "POST", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`).Header().Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("initialize must open a session")
	}
	for name, c := range map[string]struct {
		hdr  []string
		want int
	}{
		"missing": {nil, http.StatusBadRequest},
		"unknown": {[]string{"Mcp-Session-Id", "nope"}, http.StatusNotFound},
		"valid":   {[]string{"Mcp-Session-Id", sid}, http.StatusOK},
	} {
		if rec := mcpRaw(api, "POST", mcpPing, c.hdr...); rec.Code != c.want {
			t.Fatalf("%s session: got %d", name, rec.Code)
		}
	}
	if rec := mcpRaw(api, "POST", `[`+mcpPing+`]`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a batch needs the session too, got %d", rec.Code)
	}
	if rec := mcpRaw(api, "GET", ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST, DELETE" {
		t.Fatalf("GET: %d %v", rec.Code, rec.Header())
	}

	if rec := mcpRaw(api, "DELETE", "", "Mcp-Session-Id", sid); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE got %d", rec.Code)
	}
	if rec := mcpRaw(api, "POST", mcpPing, "Mcp-Session-Id", sid); rec.Code != http.StatusNotFound {
		t.Fatalf("a deleted session must be gone, got %d", rec.Code)
	}

	sid = mcpRaw(api, "POST", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`).Header().Get("Mcp-Session-Id")
	time.Sleep(200 * time.Millisecond)
	if rec := mcpRaw(api, "POST", mcpPing, "Mcp-Session-Id", sid); rec.Code != http.StatusNotFound {
		t.Fatalf("an idle session must expire, got %d", rec.Code)
	}
}

type mcpEventsOut struct{ Body server.SSE }

type mcpBlobOut struct{ Body io.Reader }

func mcpStreamAPI(t *testing.T) *server.API {
	t.Helper()
	api := server.New("streams", "1")
	api.MaxBodyBytes = 200
	events := func(n int) func(context.Context, *struct{}) (*mcpEventsOut, error) {
		return func(ctx context.Context, in *struct{}) (*mcpEventsOut, error) {
			return &mcpEventsOut{Body: func(ctx context.Context, send func(server.SSEEvent) error) error {
				for i := 1; n < 0 || i <= n; i++ {
					if err := send(server.SSEEvent{ID: strconv.Itoa(i), Event: "n", Data: map[string]int{"i": i}}); err != nil {
						return err
					}
				}
				return nil
			}}, nil
		}
	}
	server.Register(api, server.Operation{Method: "GET", Path: "/three", OperationID: "three", MCP: true}, events(3))
	server.Register(api, server.Operation{Method: "GET", Path: "/forever", OperationID: "forever", MCP: true}, events(-1))
	server.Register(api, server.Operation{Method: "GET", Path: "/blob", OperationID: "blob", MCP: true},
		func(ctx context.Context, in *struct{}) (*mcpBlobOut, error) {
			return &mcpBlobOut{Body: strings.NewReader("hello")}, nil
		})
	server.Register(api, server.Operation{Method: "GET", Path: "/hidden", OperationID: "hidden"}, events(1))
	return api
}

func TestMCPStreamTools(t *testing.T) {
	api := mcpStreamAPI(t)
	call := func(name, extra string) map[string]any {
		_, out := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`"`+extra+`}}`)
		return out["result"].(map[string]any)
	}

	res := call("three", "")
	body := res["structuredContent"].(map[string]any)["body"].([]any)
	if len(body) != 3 || body[0].(map[string]any)["data"] != `{"i":1}` || body[2].(map[string]any)["id"] != "3" || body[1].(map[string]any)["event"] != "n" {
		t.Fatalf("three: %v", res)
	}

	if got := call("blob", "")["structuredContent"].(map[string]any)["body"]; got != "aGVsbG8=" {
		t.Fatalf("blob body is base64 like any raw body: %v", got)
	}

	res = call("forever", "")
	if n := len(res["structuredContent"].(map[string]any)["body"].([]any)); n == 0 || n > 20 {
		t.Fatalf("forever must be cut off by MaxBodyBytes, got %d events", n)
	}
	if c := res["content"].([]any); len(c) != 2 || !strings.Contains(c[1].(map[string]any)["text"].(string), "cut off") {
		t.Fatalf("a cut-off result must say so: %v", res["content"])
	}

	_, out := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		if tool.(map[string]any)["name"] == "hidden" {
			t.Fatal("hidden is not a tool")
		}
		if tool.(map[string]any)["name"] == "three" && tool.(map[string]any)["outputSchema"].(map[string]any)["properties"].(map[string]any)["body"].(map[string]any)["type"] != "array" {
			t.Fatalf("an SSE tool returns an array of events: %v", tool)
		}
	}
	if _, out := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hidden"}}`); out["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("a stream route without MCP: true is not callable: %v", out)
	}
}

func TestMCPProgress(t *testing.T) {
	api := mcpStreamAPI(t)
	const call = `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"three","_meta":{"progressToken":"tok"}}}`

	rec := mcpRaw(api, "POST", call, "Accept", "application/json, text/event-stream")
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	msgs := strings.Split(strings.TrimSpace(rec.Body.String()), "\n\n")
	if len(msgs) != 4 {
		t.Fatalf("want 3 progress notifications and the result, got %d: %s", len(msgs), rec.Body)
	}
	for i, m := range msgs[:3] {
		var n struct {
			Method string
			Params struct {
				ProgressToken string
				Progress      int
				Message       string
			}
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(m, "data: ")), &n); err != nil || n.Method != "notifications/progress" || n.Params.ProgressToken != "tok" || n.Params.Progress != i+1 || !strings.Contains(n.Params.Message, `"data"`) {
			t.Fatalf("notification %d: %v %s", i, err, m)
		}
	}
	var final struct {
		ID     int
		Result struct{ StructuredContent struct{ Body []any } }
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(msgs[3], "data: ")), &final); err != nil || final.ID != 9 || len(final.Result.StructuredContent.Body) != 3 {
		t.Fatalf("final message: %v %s", err, msgs[3])
	}

	// Without the token or without Accept: text/event-stream the answer is plain JSON.
	for name, c := range map[string]struct{ body, accept string }{
		"no token":  {strings.Replace(call, `,"_meta":{"progressToken":"tok"}`, "", 1), "text/event-stream"},
		"no accept": {call, "application/json"},
	} {
		rec := mcpRaw(api, "POST", c.body, "Accept", c.accept)
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("%s: Content-Type %q", name, ct)
		}
	}
}

type mcpUploadIn struct {
	Form struct {
		Name string                `form:"name" required:"true"`
		File *multipart.FileHeader `form:"file"`
	}
}

func TestMCPFormTool(t *testing.T) {
	api := server.New("x", "1")
	server.Register(api, server.Operation{Method: "POST", Path: "/f", OperationID: "upload", MCP: true},
		func(ctx context.Context, in *mcpUploadIn) (*struct{ Body string }, error) {
			f, err := in.Form.File.Open()
			if err != nil {
				return nil, err
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			return &struct{ Body string }{in.Form.Name + ":" + in.Form.File.Filename + ":" + string(b)}, nil
		})
	_, out := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"upload","arguments":{"name":"a","file":"aGk="}}}`)
	if got := out["result"].(map[string]any)["structuredContent"]; got.(map[string]any)["body"] != "a:file:hi" {
		t.Fatalf("a form tool takes files as base64, named after their field: %v", out)
	}
	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"upload","arguments":{}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("a required form field is checked: %v", out)
	}
}

func TestMCP(t *testing.T) {
	api := mcpAPI(t)

	_, out := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	res := out["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" || res["serverInfo"].(map[string]any)["name"] != "pets" {
		t.Fatalf("initialize: %v", out)
	}

	if code, _ := mcpCall(t, api, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted {
		t.Fatalf("notification status %d", code)
	}

	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("want 2 tools (deletePet is not opted in), got %v", tools)
	}
	create, get := tools[0].(map[string]any), tools[1].(map[string]any)
	if create["name"] != "createPet" || get["name"] != "getPet" || get["title"] != "Get a pet" {
		t.Fatalf("tools: %v", tools)
	}
	if get["annotations"].(map[string]any)["readOnlyHint"] != true || create["annotations"] != nil {
		t.Fatalf("annotations: %v", tools)
	}
	schema, _ := json.Marshal(create["inputSchema"])
	if !strings.Contains(string(schema), `"required":["body"]`) || !strings.Contains(string(schema), `"$ref":"#/$defs/`) || !strings.Contains(string(schema), `"$defs":{`) {
		t.Fatalf("createPet inputSchema not self-contained: %s", schema)
	}

	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"getPet","arguments":{"id":7}}}`)
	res = out["result"].(map[string]any)
	if res["isError"] != nil || res["structuredContent"].(map[string]any)["body"].(map[string]any)["name"] != "rex" {
		t.Fatalf("getPet call: %v", out)
	}

	for _, args := range []string{`{"id":404}`, `{}`} {
		_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"getPet","arguments":`+args+`}}`)
		if out["result"].(map[string]any)["isError"] != true {
			t.Fatalf("getPet %s should be a tool error: %v", args, out)
		}
	}

	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"createPet","arguments":{"body":{"name":"x"}}}}`)
	if res = out["result"].(map[string]any); res["isError"] != true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "validation") {
		t.Fatalf("createPet validation should fail: %v", out)
	}

	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"deletePet","arguments":{"id":1}}}`)
	if out["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("non-opted-in tool must be unknown: %v", out)
	}

	_, out = mcpCall(t, api, `{"jsonrpc":"2.0","id":7,"method":"nope"}`)
	if out["error"].(map[string]any)["code"] != float64(-32601) || out["id"] != float64(7) {
		t.Fatalf("unknown method: %v", out)
	}

	_, out = mcpCall(t, api, `{bad`)
	if out["error"].(map[string]any)["code"] != float64(-32700) {
		t.Fatalf("parse error: %v", out)
	}

	if code, _ := mcpCall(t, api, `{"jsonrpc":"2.0","id":8,"method":"ping"}`, "Origin", "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("cross-origin request got %d", code)
	}
}

func TestMCPDisabledWithoutTools(t *testing.T) {
	api := server.New("x", "1")
	if code, _ := mcpCall(t, api, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != http.StatusNotFound {
		t.Fatalf("no MCP tools should mean no endpoint, got %d", code)
	}
}
