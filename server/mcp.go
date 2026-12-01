package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MCP (Model Context Protocol) endpoint: operations registered with Operation.MCP become tools.
// Calls run through the normal HTTP pipeline, so middleware, security and validation apply as for REST.

var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const (
	mcpSessionHeader = "Mcp-Session-Id"
	mcpMaxBatch      = 100
	mcpMaxSessions   = 10000
)

var refRE = regexp.MustCompile(`"\$ref":"` + regexp.QuoteMeta(refPrefix) + `([^"]+)"`)

type mcpRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpEvent is one server-sent event of an SSE route, as a tool returns it.
type mcpEvent struct {
	ID    string `json:"id,omitempty"`
	Event string `json:"event,omitempty"`
	Data  string `json:"data"`
}

var eventsSchema = &Schema{Type: "array", Items: sseEventSchema}

// toolSchema returns s as a self-contained JSON Schema, with referenced components under $defs.
func (a *API) toolSchema(s *Schema) json.RawMessage {
	b, _ := json.Marshal(s)
	defs := map[string]json.RawMessage{}
	for pending := b; len(pending) > 0; {
		var next []byte
		for _, sub := range refRE.FindAllSubmatch(pending, -1) {
			name := string(sub[1])
			if _, seen := defs[name]; !seen {
				defs[name], _ = json.Marshal(a.reg.schemas[name])
				next = append(next, defs[name]...)
			}
		}
		pending = next
	}
	var doc map[string]json.RawMessage
	json.Unmarshal(b, &doc)
	if len(defs) > 0 {
		doc["$defs"], _ = json.Marshal(defs)
	}
	out, _ := json.Marshal(doc)
	return bytes.ReplaceAll(out, []byte(refPrefix), []byte("#/$defs/"))
}

func (a *API) mcpTool(m *grpcMethod) map[string]any {
	in := *m.req
	in.Required = nil
	for i, p := range m.in.params {
		if p.required && !p.hasDef {
			in.Required = append(in.Required, m.reqNames[i])
		}
	}
	if m.in.body != nil && m.in.body.required {
		in.Required = append(in.Required, m.reqNames[len(m.reqNames)-1])
	}
	t := map[string]any{
		"name":        m.op.OperationID,
		"description": cmp.Or(m.op.Description, m.op.Summary),
		"inputSchema": a.toolSchema(&in),
	}
	if len(m.resp.Properties) > 0 {
		out := *m.resp
		if m.out.body != nil && m.out.body.sse {
			out.Properties = maps.Clone(out.Properties)
			out.Properties[m.respNames[len(m.respNames)-1]] = eventsSchema
		}
		t["outputSchema"] = a.toolSchema(&out)
	}
	if m.op.Summary != "" {
		t["title"] = m.op.Summary
	}
	if m.op.Method == http.MethodGet || m.op.Method == http.MethodHead {
		t["annotations"] = map[string]bool{"readOnlyHint": true}
	}
	return t
}

// mcpSessions holds the live sessions of the endpoint: id -> last use.
type mcpSessions struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (s *mcpSessions) create(ttl time.Duration) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.seen) >= mcpMaxSessions {
		// shortcut: expired sessions are only swept when the table is full (O(n) scan), a janitor goroutine would need a Close.
		for id, t := range s.seen {
			if now.Sub(t) > ttl {
				delete(s.seen, id)
			}
		}
		if len(s.seen) >= mcpMaxSessions {
			return "", false
		}
	}
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	s.seen[id] = now
	return id, true
}

// touch reports whether id is a live session and, if so, keeps it alive.
func (s *mcpSessions) touch(id string, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.seen[id]
	if ok && time.Since(t) > ttl {
		delete(s.seen, id)
		ok = false
	}
	if ok {
		s.seen[id] = time.Now()
	}
	return ok
}

func (s *mcpSessions) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, id)
}

// mcpLive checks the session header of a request and writes the error if it is not a live session.
func (a *API) mcpLive(w http.ResponseWriter, r *http.Request) bool {
	id := r.Header.Get(mcpSessionHeader)
	switch {
	case id == "":
		WriteError(w, NewError(http.StatusBadRequest, "missing "+mcpSessionHeader+" header"))
	case !a.mcpSess.touch(id, a.MCPSessionTTL):
		WriteError(w, NewError(http.StatusNotFound, "unknown or expired MCP session, send a new initialize request"))
	default:
		return true
	}
	return false
}

// mcpWriter answers one HTTP request with JSON, or as an event stream once progress has to be sent first.
type mcpWriter struct {
	w   http.ResponseWriter
	sse bool
}

func (m *mcpWriter) send(v any) {
	b, _ := json.Marshal(v)
	if !m.sse {
		m.w.Header().Set("Content-Type", jsonMIME)
		m.w.Write(b)
		return
	}
	fmt.Fprintf(m.w, "data: %s\n\n", b)
	http.NewResponseController(m.w).Flush()
}

func (m *mcpWriter) startSSE() {
	if !m.sse {
		m.sse = true
		h := m.w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
	}
}

func rpcError(id json.RawMessage, code int, msg string) map[string]any {
	if id == nil {
		id = json.RawMessage("null")
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": mcpError{code, msg}}
}

func (a *API) serveMCP(w http.ResponseWriter, r *http.Request) {
	// The MCP spec requires Origin checks to stop DNS-rebinding attacks from browsers.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			WriteError(w, NewError(http.StatusForbidden, "cross-origin MCP requests are not allowed"))
			return
		}
	}
	sessions := a.MCPSessionTTL > 0
	switch {
	case r.Method == http.MethodPost:
	case r.Method == http.MethodDelete && sessions:
		if a.mcpLive(w, r) {
			a.mcpSess.drop(r.Header.Get(mcpSessionHeader))
			w.WriteHeader(http.StatusNoContent)
		}
		return
	default:
		allow := http.MethodPost
		if sessions {
			allow += ", " + http.MethodDelete
		}
		w.Header().Set("Allow", allow)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	mw := &mcpWriter{w: w}
	var reqs []mcpRequest
	batch := false
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, a.MaxBodyBytes))
	if err == nil {
		if t := bytes.TrimSpace(data); bytes.HasPrefix(t, []byte("[")) {
			batch = true
			err = json.Unmarshal(t, &reqs)
		} else {
			reqs = make([]mcpRequest, 1)
			err = json.Unmarshal(t, &reqs[0])
		}
	}
	if err != nil {
		mw.send(rpcError(nil, -32700, "parse error: "+err.Error()))
		return
	}
	if len(reqs) == 0 || len(reqs) > mcpMaxBatch {
		mw.send(rpcError(nil, -32600, "a batch holds 1 to "+strconv.Itoa(mcpMaxBatch)+" messages"))
		return
	}
	if sessions && (batch || reqs[0].Method != "initialize") && !a.mcpLive(w, r) {
		return
	}
	var replies []any
	for _, req := range reqs {
		if msg := a.mcpHandle(mw, r, req, batch); msg != nil {
			replies = append(replies, msg)
		}
	}
	switch {
	case len(replies) == 0:
		w.WriteHeader(http.StatusAccepted) // only notifications: nothing to answer
	case batch:
		mw.send(replies)
	default:
		mw.send(replies[0])
	}
}

// mcpHandle answers one JSON-RPC message, or returns nil for a notification.
func (a *API) mcpHandle(mw *mcpWriter, r *http.Request, req mcpRequest, batch bool) map[string]any {
	if req.ID == nil {
		return nil
	}
	reply := func(result any) map[string]any {
		return map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}
	}
	switch req.Method {
	case "initialize":
		if batch {
			return rpcError(req.ID, -32600, "initialize cannot be part of a batch")
		}
		if a.MCPSessionTTL > 0 {
			id, ok := a.mcpSess.create(a.MCPSessionTTL)
			if !ok {
				return rpcError(req.ID, -32000, "too many MCP sessions")
			}
			mw.w.Header().Set(mcpSessionHeader, id)
		}
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		version := mcpVersions[0]
		if slices.Contains(mcpVersions, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		return reply(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": a.Spec.Info.Title, "version": a.Spec.Info.Version},
		})
	case "ping":
		return reply(map[string]any{})
	case "tools/list":
		tools := []map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(a.mcpTools)) {
			tools = append(tools, a.mcpTool(a.mcpTools[name]))
		}
		return reply(map[string]any{"tools": tools})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		json.Unmarshal(req.Params, &p)
		m := a.mcpTools[p.Name]
		if m == nil {
			return rpcError(req.ID, -32602, "unknown tool "+p.Name)
		}
		var progress func(int, mcpEvent)
		if m.out.body != nil && m.out.body.sse && !batch && p.Meta.ProgressToken != nil && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			progress = func(n int, e mcpEvent) {
				msg, _ := json.Marshal(e)
				mw.startSSE()
				mw.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{
					"progressToken": p.Meta.ProgressToken, "progress": n, "message": string(msg),
				}})
			}
		}
		return reply(a.callTool(r, m, p.Arguments, progress))
	}
	return rpcError(req.ID, -32601, "method not found: "+req.Method)
}

// streamRecorder records the response of a route called by MCP or gRPC. A stream or SSE route can write for
// ever, so once it has written more than limit bytes the call is cancelled and its next write fails.
// With onEvent (SSE) or onChunk (io.Reader), a 2xx body is handed over as it is written instead of kept;
// an error from them cancels the call too.
type streamRecorder struct {
	grpcRecorder
	limit, size int64
	cancel      context.CancelFunc
	truncated   bool
	onEvent     func(mcpEvent) error
	onChunk     func([]byte) error
	line        []byte
	cur         mcpEvent
	hasData     bool
}

func (r *streamRecorder) Flush() {}

func (r *streamRecorder) Write(p []byte) (int, error) {
	if r.size+int64(len(p)) > r.limit {
		r.truncated = true
		r.cancel()
		return 0, context.Canceled
	}
	r.size += int64(len(p))
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if (r.onEvent == nil && r.onChunk == nil) || r.status < 200 || r.status > 299 {
		return r.grpcRecorder.Write(p)
	}
	if r.onChunk != nil {
		if err := r.onChunk(p); err != nil {
			r.cancel()
			return 0, err
		}
		return len(p), nil
	}
	r.line = append(r.line, p...)
	for i := bytes.IndexByte(r.line, '\n'); i >= 0; i = bytes.IndexByte(r.line, '\n') {
		line := strings.TrimSuffix(string(r.line[:i]), "\r")
		r.line = r.line[i+1:]
		if line == "" {
			if r.hasData {
				if err := r.onEvent(r.cur); err != nil {
					r.cancel()
					return 0, err
				}
			}
			r.cur, r.hasData = mcpEvent{}, false
			continue
		}
		name, val, _ := strings.Cut(line, ":")
		val = strings.TrimPrefix(val, " ")
		switch name {
		case "id":
			r.cur.ID = val
		case "event":
			r.cur.Event = val
		case "data":
			if r.hasData {
				r.cur.Data += "\n"
			}
			r.cur.Data += val
			r.hasData = true
		}
	}
	return len(p), nil
}

func (a *API) callTool(r *http.Request, m *grpcMethod, args json.RawMessage, progress func(int, mcpEvent)) map[string]any {
	fail := func(msg string) map[string]any {
		return map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": msg}}}
	}
	doc := map[string]any{}
	if len(args) > 0 && string(args) != "null" {
		v, err := decodeJSON(args)
		var ok bool
		if doc, ok = v.(map[string]any); err != nil || !ok {
			return fail("arguments must be a JSON object")
		}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := m.newRequest(ctx, r, doc)
	if err != nil {
		return fail(err.Error())
	}
	rec := &streamRecorder{grpcRecorder: grpcRecorder{header: http.Header{}}, limit: math.MaxInt64, cancel: cancel}
	if b := m.out.body; b != nil && (b.stream || b.sse) {
		rec.limit = a.MaxBodyBytes
	}
	var events []mcpEvent
	if b := m.out.body; b != nil && b.sse {
		events = []mcpEvent{}
		rec.onEvent = func(e mcpEvent) error {
			events = append(events, e)
			if progress != nil {
				progress(len(events), e)
			}
			return nil
		}
	}
	a.handler.ServeHTTP(rec, req)
	if status := cmp.Or(rec.status, http.StatusOK); status < 200 || status > 299 {
		return fail(problemOf(rec.body.Bytes(), status).summary())
	}
	resp, err := m.responseDoc(&rec.grpcRecorder)
	if err != nil {
		return fail("could not read the response: " + err.Error())
	}
	if events != nil {
		resp[m.respNames[len(m.respNames)-1]] = events
	}
	text, _ := json.Marshal(resp)
	content := []map[string]string{{"type": "text", "text": string(text)}}
	if rec.truncated {
		content = append(content, map[string]string{"type": "text", "text": "output cut off after " + strconv.FormatInt(rec.limit, 10) + " bytes"})
	}
	return map[string]any{"content": content, "structuredContent": resp}
}
