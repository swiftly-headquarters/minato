package server

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	grpcCancelled        = 1
	grpcUnknown          = 2
	grpcInvalidArgument  = 3
	grpcDeadlineExceeded = 4
	grpcNotFound         = 5
	grpcPermissionDenied = 7
	grpcExhausted        = 8
	grpcPrecondition     = 9
	grpcAborted          = 10
	grpcUnimplemented    = 12
	grpcInternal         = 13
	grpcUnavailable      = 14
	grpcUnauthenticated  = 16
)

// Response messages smaller than this are not worth gzipping, even when the client accepts it.
const grpcCompressMin = 1024

type msgField struct {
	index  []int
	num    int
	name   string
	schema *Schema
}

type grpcMethod struct {
	name      string
	op        Operation
	in        *input
	out       *output
	req       *Schema
	resp      *Schema
	reqNames  []string
	respNames []string

	clientStream, serverStream bool
	stream                     *Schema      // each message of a streamed route: an SSE event or a chunk of an io.Reader body
	native                     http.Handler // a GRPC*Stream method, behind its group's middleware and security
}

func (m *grpcMethod) route() string {
	if m.native != nil {
		return "gRPC stream " + m.op.OperationID
	}
	return m.op.Method + " " + m.op.Path
}

var (
	sseEventSchema = numbered(&Schema{Type: "object", Required: []string{"data"}, order: []string{"id", "event", "data"}, Properties: map[string]*Schema{
		"id": {Type: "string"}, "event": {Type: "string"}, "data": {Type: "string"},
	}})
	chunkSchema = numbered(&Schema{Type: "object", order: []string{"body"}, Properties: map[string]*Schema{"body": {Type: "string", Format: "byte"}}})
)

func numbered(s *Schema) *Schema {
	s.number(nil)
	return s
}

func protoIdent(name string) string {
	var b strings.Builder
	for _, c := range name {
		if c < unicode.MaxASCII && (unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_') {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" || unicode.IsDigit(rune(s[0])) {
		s = "_" + s
	}
	return s
}

func camel(name string) string {
	var b strings.Builder
	up := true
	for _, c := range name {
		switch {
		case c <= unicode.MaxASCII && (unicode.IsLetter(c) || unicode.IsDigit(c)):
			if up {
				c = unicode.ToUpper(c)
			}
			b.WriteRune(c)
			up = false
		default:
			up = true
		}
	}
	s := b.String()
	if s == "" || unicode.IsDigit(rune(s[0])) {
		s = "M" + s
	}
	return s
}

func buildMessage(fields []msgField) (*Schema, []string) {
	names := make([]string, len(fields))
	used := map[string]bool{}
	for i, f := range fields {
		names[i] = uniqueIdent(protoIdent(f.name), used)
	}
	idx := make([]int, len(fields))
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return slices.Compare(fields[a].index, fields[b].index) })
	s := &Schema{Type: "object", Properties: map[string]*Schema{}}
	explicit := map[string]int{}
	for _, i := range idx {
		s.order = append(s.order, names[i])
		s.Properties[names[i]] = fields[i].schema
		if fields[i].num != 0 {
			explicit[names[i]] = fields[i].num
		}
	}
	s.number(explicit)
	return s, names
}

func bodySchema(f *field) *Schema {
	if f.schema == nil {
		return &Schema{Type: "string", Format: "byte"}
	}
	return f.schema
}

func (a *API) addMethod(m *grpcMethod) {
	if other, dup := a.grpcMethods[m.name]; dup {
		panic(fmt.Sprintf("minato: %s and %s both become the gRPC method %s, give one a different OperationID", m.route(), other.route(), m.name))
	}
	a.grpcMethods[m.name] = m
}

// addGRPC maps a route to a gRPC method: unary, or server streaming when the body is an io.Reader or SSE.
func (a *API) addGRPC(op Operation, in *input, out *output) *grpcMethod {
	m := &grpcMethod{name: camel(op.OperationID), op: op, in: in, out: out}
	var req, resp []msgField
	for _, p := range in.params {
		s := p.schema
		if p.file { // an uploaded file travels as its content
			s = &Schema{Type: "string", Format: "byte"}
			if p.schema.Type == "array" {
				s = &Schema{Type: "array", Items: s}
			}
		}
		req = append(req, msgField{p.index, p.num, p.name, s})
	}
	if in.body != nil {
		req = append(req, msgField{in.body.index, in.body.num, "body", bodySchema(in.body)})
	}
	for _, h := range out.headers {
		resp = append(resp, msgField{h.index, h.num, h.name, h.schema})
	}
	if out.body != nil {
		resp = append(resp, msgField{out.body.index, out.body.num, "body", bodySchema(out.body)})
	}
	m.req, m.reqNames = buildMessage(req)
	m.resp, m.respNames = buildMessage(resp)
	switch {
	case out.body != nil && out.body.sse:
		m.serverStream, m.stream = true, sseEventSchema
	case out.body != nil && out.body.stream:
		m.serverStream, m.stream = true, chunkSchema
	}
	a.addMethod(m)
	return m
}

var reflectionServices = map[string]bool{"grpc.reflection.v1.ServerReflection": true, "grpc.reflection.v1alpha.ServerReflection": true}

func isGRPC(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if len(ct) < len("application/grpc") || !strings.EqualFold(ct[:len("application/grpc")], "application/grpc") {
		return false
	}
	mt, _, _ := mime.ParseMediaType(ct)
	mt = strings.Replace(mt, "application/grpc-web-text", "application/grpc", 1)
	mt = strings.Replace(mt, "application/grpc-web", "application/grpc", 1)
	return mt == "application/grpc" || strings.HasPrefix(mt, "application/grpc+")
}

func isGRPCWeb(ct string) bool { return strings.HasPrefix(ct, "application/grpc-web") }

func grpcEscape(msg string) string {
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	var b strings.Builder
	for i := range len(msg) {
		c := msg[i]
		if c >= 0x20 && c <= 0x7e && c != '%' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// grpcWriter writes the response of a call (messages, then the status) in the framing of its content type.
// send and finish may be called from several goroutines.
type grpcWriter struct {
	w             http.ResponseWriter
	ct            string
	web, text, gz bool
	mu            sync.Mutex
	started, done bool
}

func newGRPCWriter(w http.ResponseWriter, r *http.Request, ct string) *grpcWriter {
	g := &grpcWriter{w: w, ct: ct, web: isGRPCWeb(ct), text: strings.HasPrefix(ct, "application/grpc-web-text")}
	for _, e := range strings.Split(r.Header.Get("Grpc-Accept-Encoding"), ",") {
		g.gz = g.gz || strings.EqualFold(strings.TrimSpace(e), "gzip")
	}
	return g
}

// head sets the response headers: the handler's headers become metadata, except the transport's own.
func (g *grpcWriter) head(meta http.Header) {
	h := g.w.Header()
	for k, vs := range meta {
		if !grpcSkipHeaders[k] && !strings.HasPrefix(k, "Grpc-") && !strings.HasPrefix(k, "Content-") {
			h[k] = vs
		}
	}
	h.Set("Content-Type", g.ct)
	h.Set("Grpc-Accept-Encoding", "identity,gzip")
	if g.gz {
		h.Set("Grpc-Encoding", "gzip")
	}
}

func (g *grpcWriter) frame(flag byte, payload []byte) error {
	f := make([]byte, 5, 5+len(payload))
	f[0] = flag
	binary.BigEndian.PutUint32(f[1:], uint32(len(payload)))
	f = append(f, payload...)
	if g.text {
		f = []byte(base64.StdEncoding.EncodeToString(f))
	}
	if _, err := g.w.Write(f); err != nil {
		return err
	}
	if err := http.NewResponseController(g.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// send writes one message. meta becomes the response headers when it is the first.
func (g *grpcWriter) send(meta http.Header, payload []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return errors.New("minato: the gRPC call has already ended")
	}
	if !g.started {
		g.head(meta)
		g.w.WriteHeader(http.StatusOK)
		g.started = true
	}
	var flag byte
	if g.gz && len(payload) >= grpcCompressMin {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(payload)
		zw.Close()
		payload, flag = buf.Bytes(), 1
	}
	return g.frame(flag, payload)
}

// finish ends the call with a status. Before any message it is a trailers-only response. Later calls do nothing.
func (g *grpcWriter) finish(meta http.Header, code int, msg string, details []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return
	}
	g.done = true
	st := [][2]string{{"Grpc-Status", strconv.Itoa(code)}}
	if msg != "" {
		st = append(st, [2]string{"Grpc-Message", grpcEscape(msg)})
	}
	if details != nil {
		st = append(st, [2]string{"Grpc-Status-Details-Bin", base64.RawStdEncoding.EncodeToString(details)})
	}
	h := g.w.Header()
	switch {
	case !g.started:
		g.head(meta)
		for _, kv := range st {
			h.Set(kv[0], kv[1])
		}
		g.w.WriteHeader(http.StatusOK)
	case g.web:
		var b strings.Builder
		for _, kv := range st {
			b.WriteString(strings.ToLower(kv[0]) + ":" + kv[1] + "\r\n")
		}
		g.frame(0x80, []byte(b.String()))
	default:
		for _, kv := range st {
			h.Set(http.TrailerPrefix+kv[0], kv[1])
		}
	}
}

func httpToGRPC(status int) int {
	switch status {
	case http.StatusUnauthorized:
		return grpcUnauthenticated
	case http.StatusForbidden:
		return grpcPermissionDenied
	case http.StatusNotFound:
		return grpcNotFound
	case http.StatusConflict:
		return grpcAborted
	case http.StatusPreconditionFailed:
		return grpcPrecondition
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return grpcExhausted
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return grpcDeadlineExceeded
	case 499:
		return grpcCancelled
	case http.StatusNotImplemented:
		return grpcUnimplemented
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return grpcUnavailable
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity, http.StatusNotAcceptable:
		return grpcInvalidArgument
	}
	switch {
	case status >= 500:
		return grpcInternal
	case status >= 400:
		return grpcPrecondition
	}
	return grpcUnknown
}

// problemOf reads the problem+json body of an error response.
func problemOf(body []byte, status int) *ErrorModel {
	var em ErrorModel
	if json.Unmarshal(body, &em) != nil {
		em = ErrorModel{}
	}
	em.Status = status
	return &em
}

// summary is the problem as one line: the detail, then each validation problem.
func (em *ErrorModel) summary() string {
	msg := cmp.Or(em.Detail, em.Title, http.StatusText(em.Status))
	for _, e := range em.Errors {
		msg += "; " + e.Location + ": " + e.Message
	}
	return msg
}

// grpcStatus is the gRPC status of a failed call. Validation problems are also sent as the details of a
// google.rpc.Status (grpc-status-details-bin), in a google.rpc.BadRequest, which clients can read as typed fields.
func grpcStatus(ctx context.Context, em *ErrorModel) (code int, msg string, details []byte) {
	code, msg = httpToGRPC(em.Status), em.summary()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		code = grpcDeadlineExceeded
	case errors.Is(ctx.Err(), context.Canceled):
		code = grpcCancelled
	}
	if len(em.Errors) == 0 {
		return code, msg, nil
	}
	var violations []byte
	for _, e := range em.Errors {
		violations = appendLen(violations, 1, appendLen(appendLen(nil, 1, []byte(e.Location)), 2, []byte(e.Message)))
	}
	detail := appendLen(appendLen(nil, 1, []byte("type.googleapis.com/google.rpc.BadRequest")), 2, violations)
	return code, msg, appendLen(appendLen(appendVarintField(nil, 1, uint64(code)), 2, []byte(msg)), 3, detail)
}

func grpcFailed(ctx context.Context, out *grpcWriter, rec *grpcRecorder) {
	code, msg, details := grpcStatus(ctx, problemOf(rec.body.Bytes(), cmp.Or(rec.status, http.StatusOK)))
	out.finish(rec.header, code, msg, details)
}

func parseGRPCTimeout(v string) (time.Duration, bool) {
	if len(v) < 2 || len(v) > 9 {
		return 0, false
	}
	n, err := strconv.ParseUint(v[:len(v)-1], 10, 32)
	if err != nil {
		return 0, false
	}
	unit := map[byte]time.Duration{'H': time.Hour, 'M': time.Minute, 'S': time.Second, 'm': time.Millisecond, 'u': time.Microsecond, 'n': time.Nanosecond}[v[len(v)-1]]
	if unit == 0 || n > uint64(math.MaxInt64/int64(unit)) {
		return 0, false
	}
	return time.Duration(n) * unit, true
}

// grpcReader reads the request messages of a call.
type grpcReader struct {
	body     io.Reader
	limit    int64
	encoding string
	src      io.Closer // the request body: closing it unblocks a read that waits for the client
}

// next reads one message. It returns io.EOF once the client has sent all of them.
func (g *grpcReader) next() ([]byte, int, error) {
	var prefix [5]byte
	if _, err := io.ReadFull(g.body, prefix[:]); err != nil {
		if err == io.EOF {
			return nil, 0, io.EOF
		}
		return nil, grpcInvalidArgument, errors.New("truncated message")
	}
	n := binary.BigEndian.Uint32(prefix[1:])
	if int64(n) > g.limit {
		return nil, grpcExhausted, fmt.Errorf("message is larger than the %d byte limit", g.limit)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(g.body, payload); err != nil {
		return nil, grpcInvalidArgument, errors.New("truncated message")
	}
	switch prefix[0] {
	case 0:
	case 1:
		if g.encoding != "gzip" {
			return nil, grpcInternal, errors.New("compressed message without a supported grpc-encoding")
		}
		zr, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return nil, grpcInvalidArgument, errors.New("invalid gzip message")
		}
		out, err := io.ReadAll(io.LimitReader(zr, g.limit+1))
		if err != nil {
			return nil, grpcInvalidArgument, errors.New("invalid gzip message")
		}
		if int64(len(out)) > g.limit {
			return nil, grpcExhausted, fmt.Errorf("message is larger than the %d byte limit", g.limit)
		}
		payload = out
	default:
		return nil, grpcInternal, errors.New("invalid message flag")
	}
	return payload, 0, nil
}

// single reads the only message of a unary or server-streaming call; none at all is an empty message.
func (g *grpcReader) single() ([]byte, int, error) {
	payload, code, err := g.next()
	switch {
	case err == io.EOF:
		return nil, 0, nil
	case err != nil:
		return nil, code, err
	}
	if _, _, err := g.next(); err != io.EOF {
		return nil, grpcInvalidArgument, errors.New("a unary call takes exactly one message")
	}
	return payload, 0, nil
}

// base64Reader decodes grpc-web-text: base64 that may be several padded chunks one after the other.
type base64Reader struct {
	r   io.Reader
	buf []byte
}

func (b *base64Reader) Read(p []byte) (int, error) {
	for len(b.buf) == 0 {
		var q [4]byte
		if _, err := io.ReadFull(b.r, q[:]); err != nil {
			if err == io.ErrUnexpectedEOF {
				err = errors.New("invalid base64")
			}
			return 0, err
		}
		var out [3]byte
		n, err := base64.StdEncoding.Decode(out[:], q[:])
		if err != nil {
			return 0, err
		}
		b.buf = append(b.buf[:0], out[:n]...)
	}
	n := copy(p, b.buf)
	b.buf = b.buf[n:]
	return n, nil
}

type grpcRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *grpcRecorder) Header() http.Header { return r.header }

func (r *grpcRecorder) WriteHeader(code int) {
	if r.status == 0 && code >= 200 {
		r.status = code
	}
}

func (r *grpcRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(p)
}

var grpcSkipHeaders = map[string]bool{
	"Content-Type": true, "Content-Length": true, "Te": true, "Accept": true, "Accept-Encoding": true,
	"Grpc-Timeout": true, "Grpc-Encoding": true, "Grpc-Accept-Encoding": true, "Grpc-Message-Type": true,
	"Transfer-Encoding": true, "Trailer": true, "Connection": true,
}

// grpcHeaders is the metadata of a call as request headers. Binary (-bin) metadata stays base64, as on the wire.
func grpcHeaders(r *http.Request) http.Header {
	hdr := http.Header{}
	for k, vs := range r.Header {
		if !grpcSkipHeaders[k] {
			hdr[k] = slices.Clone(vs)
		}
	}
	return hdr
}

func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

func values(v any) ([]string, error) {
	items := []any{v}
	if a, ok := v.([]any); ok {
		items = a
	}
	out := make([]string, 0, len(items))
	for _, x := range items {
		s, ok := scalarString(x)
		if !ok {
			return nil, errors.New("expected a scalar value")
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *grpcMethod) newRequest(ctx context.Context, r *http.Request, doc map[string]any) (*http.Request, error) {
	byName := map[string]string{}
	for i, p := range m.in.params {
		byName[p.in+"\x00"+p.name] = m.reqNames[i]
	}
	var decoded, escaped []string
	for _, seg := range strings.Split(m.op.Path, "/") {
		name, isWild := strings.CutPrefix(seg, "{")
		name, isWild = strings.CutSuffix(name, "}")
		if !isWild || name == "$" {
			decoded, escaped = append(decoded, seg), append(escaped, seg)
			continue
		}
		catchAll := strings.HasSuffix(name, "...")
		name = strings.TrimSuffix(name, "...")
		v, ok := doc[byName["path\x00"+name]]
		s, isScalar := scalarString(v)
		if !ok || !isScalar || s == "" {
			return nil, fmt.Errorf("path parameter %q is required", name)
		}
		decoded = append(decoded, s)
		if catchAll {
			parts := strings.Split(s, "/")
			for i := range parts {
				parts[i] = url.PathEscape(parts[i])
			}
			escaped = append(escaped, strings.Join(parts, "/"))
		} else {
			escaped = append(escaped, url.PathEscape(s))
		}
	}
	hdr := grpcHeaders(r)
	hdr.Set("Accept", jsonMIME)
	query, form := url.Values{}, url.Values{}
	type file struct {
		name string
		data []byte
	}
	var files []file
	for i, p := range m.in.params {
		v, ok := doc[m.reqNames[i]]
		if !ok || v == nil || p.in == "path" {
			continue
		}
		vs, err := values(v)
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", p.in, p.name, err)
		}
		for _, s := range vs {
			switch {
			case p.file:
				data, err := base64.StdEncoding.DecodeString(s)
				if err != nil {
					return nil, fmt.Errorf("form %q: invalid base64", p.name)
				}
				files = append(files, file{p.name, data})
			case p.in == "form":
				form.Add(p.name, s)
			case p.in == "query":
				query.Add(p.name, s)
			case p.in == "header":
				hdr.Add(p.name, s)
			case p.in == "cookie":
				hdr.Add("Cookie", (&http.Cookie{Name: p.name, Value: s}).String())
			}
		}
	}
	var b []byte
	switch {
	case m.in.multipart:
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for k, vs := range form {
			for _, v := range vs {
				mw.WriteField(k, v)
			}
		}
		for _, f := range files { // the file name is the form field's name: a message has no file names
			fw, _ := mw.CreateFormFile(f.name, f.name)
			fw.Write(f.data)
		}
		mw.Close()
		b = buf.Bytes()
		hdr.Set("Content-Type", mw.FormDataContentType())
	case m.in.form:
		b = []byte(form.Encode())
		hdr.Set("Content-Type", "application/x-www-form-urlencoded")
	case m.in.body != nil && doc[m.reqNames[len(m.reqNames)-1]] != nil:
		v := doc[m.reqNames[len(m.reqNames)-1]]
		if m.in.body.raw {
			s, _ := v.(string)
			raw, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, errors.New("body: invalid base64")
			}
			b = raw
			if hdr.Get("Content-Type") == "" {
				hdr.Set("Content-Type", "application/octet-stream")
			}
		} else {
			var err error
			if b, err = json.Marshal(v); err != nil {
				return nil, fmt.Errorf("body: %w", err)
			}
			hdr.Set("Content-Type", jsonMIME)
		}
	}
	var body io.ReadCloser = http.NoBody
	if b != nil {
		body = io.NopCloser(bytes.NewReader(b))
	}
	u := &url.URL{Path: strings.Join(decoded, "/"), RawPath: strings.Join(escaped, "/"), RawQuery: query.Encode()}
	req := &http.Request{
		Method: m.op.Method, URL: u, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: hdr, Body: body, ContentLength: int64(len(b)), Host: r.Host,
		RemoteAddr: r.RemoteAddr, TLS: r.TLS, RequestURI: u.RequestURI(),
	}
	return req.WithContext(ctx), nil
}

func (m *grpcMethod) responseDoc(rec *grpcRecorder) (map[string]any, error) {
	doc := map[string]any{}
	for i, h := range m.out.headers {
		raw := rec.header.Values(h.name)
		if len(raw) == 0 {
			continue
		}
		v, err := paramValue(h.schema, raw)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", h.name, err)
		}
		doc[m.respNames[i]] = v
	}
	if m.out.body == nil || rec.body.Len() == 0 {
		return doc, nil
	}
	name := m.respNames[len(m.respNames)-1]
	if m.out.body.raw || m.out.body.stream {
		doc[name] = base64.StdEncoding.EncodeToString(rec.body.Bytes())
		return doc, nil
	}
	v, err := decodeJSON(rec.body.Bytes())
	if err != nil {
		return nil, fmt.Errorf("body: %w", err)
	}
	doc[name] = v
	return doc, nil
}

func (r *registry) decodeDoc(s *Schema, payload []byte, jsonCodec bool) (map[string]any, error) {
	s = r.resolve(s)
	if !jsonCodec {
		return r.decodeMessage(s, payload, 0)
	}
	if len(payload) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(payload)
	if err != nil {
		return nil, err
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	return r.fromProtoJSON(s, doc, 0).(map[string]any), nil
}

func (a *API) encodeDoc(s *Schema, doc any, jsonCodec bool) ([]byte, error) {
	if jsonCodec {
		return json.Marshal(doc)
	}
	return a.reg.protoEncode(s, doc)
}

func (a *API) serveGRPC(w http.ResponseWriter, r *http.Request) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var jsonCodec bool
	switch mt {
	case "application/grpc", "application/grpc+proto", "application/grpc-web", "application/grpc-web+proto",
		"application/grpc-web-text", "application/grpc-web-text+proto":
	case "application/grpc+json", "application/grpc-web+json", "application/grpc-web-text+json":
		jsonCodec = true
	default:
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	out := newGRPCWriter(w, r, mt)
	service, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	m := a.grpcMethods[method]
	reflection := reflectionServices[service] && method == "ServerReflectionInfo" && !jsonCodec
	if !reflection && (service != a.GRPCService || m == nil) {
		out.finish(nil, grpcUnimplemented, "unknown method "+r.URL.Path, nil)
		return
	}
	encoding := strings.ToLower(r.Header.Get("Grpc-Encoding"))
	if encoding != "" && encoding != "identity" && encoding != "gzip" {
		out.finish(nil, grpcUnimplemented, "unsupported grpc-encoding "+encoding, nil)
		return
	}
	in := &grpcReader{body: r.Body, limit: a.MaxBodyBytes, encoding: encoding, src: r.Body}
	if out.text {
		in.body = &base64Reader{r: r.Body}
	}
	ctx := r.Context()
	if d, ok := parseGRPCTimeout(r.Header.Get("Grpc-Timeout")); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	if reflection {
		a.serveNative(ctx, r, http.HandlerFunc(a.reflectionCall), out, in, jsonCodec, true)
		return
	}
	in.limit = cmp.Or(m.op.MaxBodyBytes, a.MaxBodyBytes)
	if m.native != nil {
		a.serveNative(ctx, r, m.native, out, in, jsonCodec, m.clientStream)
		return
	}
	payload, code, err := in.single()
	if err != nil {
		out.finish(nil, code, err.Error(), nil)
		return
	}
	doc := map[string]any{}
	if len(payload) > 0 {
		if doc, err = a.reg.decodeDoc(m.req, payload, jsonCodec); err != nil {
			out.finish(nil, grpcInvalidArgument, "invalid request message: "+err.Error(), nil)
			return
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := m.newRequest(ctx, r, doc)
	if err != nil {
		out.finish(nil, grpcInvalidArgument, "invalid request message: "+err.Error(), nil)
		return
	}
	if m.serverStream {
		a.serveStreamedRoute(ctx, cancel, out, m, req, jsonCodec)
		return
	}
	rec := &grpcRecorder{header: http.Header{}}
	a.handler.ServeHTTP(rec, req)
	if status := cmp.Or(rec.status, http.StatusOK); status < 200 || status > 299 {
		grpcFailed(ctx, out, rec)
		return
	}
	resp, err := m.responseDoc(rec)
	if err == nil {
		payload, err = a.encodeDoc(m.resp, resp, jsonCodec)
	}
	if err != nil {
		slog.ErrorContext(ctx, "minato: gRPC response encoding failed", "method", m.name, "err", err)
		out.finish(rec.header, grpcInternal, "could not encode the response", nil)
		return
	}
	out.send(rec.header, payload)
	out.finish(rec.header, 0, "", nil)
}

// serveStreamedRoute answers a route whose body is SSE or an io.Reader as a server stream: one message per
// event or per write, sent as the route produces them.
func (a *API) serveStreamedRoute(ctx context.Context, cancel context.CancelFunc, out *grpcWriter, m *grpcMethod, req *http.Request, jsonCodec bool) {
	rec := &streamRecorder{grpcRecorder: grpcRecorder{header: http.Header{}}, limit: math.MaxInt64, cancel: cancel}
	send := func(v any) error {
		b, _ := json.Marshal(v)
		doc, _ := decodeJSON(b)
		payload, err := a.encodeDoc(m.stream, doc, jsonCodec)
		if err != nil {
			return err
		}
		return out.send(rec.header, payload)
	}
	if m.out.body.sse {
		rec.onEvent = func(e mcpEvent) error { return send(e) }
	} else {
		rec.onChunk = func(p []byte) error { return send(map[string][]byte{"body": p}) }
	}
	a.handler.ServeHTTP(rec, req)
	if status := cmp.Or(rec.status, http.StatusOK); status < 200 || status > 299 {
		grpcFailed(ctx, out, &rec.grpcRecorder)
		return
	}
	out.finish(rec.header, 0, "", nil)
}

type grpcCallKey struct{}

// grpcCall is a GRPC*Stream call on its way through the middleware to its handler.
type grpcCall struct {
	out       *grpcWriter
	in        *grpcReader
	jsonCodec bool
	reached   bool
}

// serveNative runs a call that h answers itself: a GRPC*Stream method or reflection. The API's middleware runs
// first, as for every call; then h reads and writes the messages through the grpcCall in the context.
func (a *API) serveNative(ctx context.Context, r *http.Request, h http.Handler, out *grpcWriter, in *grpcReader, jsonCodec, streaming bool) {
	if streaming { // ReadTimeout bounds one request, not a stream the client keeps open
		http.NewResponseController(out.w).SetReadDeadline(time.Time{})
	}
	c := &grpcCall{out: out, in: in, jsonCodec: jsonCodec}
	req := r.Clone(context.WithValue(ctx, grpcCallKey{}, c))
	req.Header, req.Body, req.ContentLength = grpcHeaders(r), http.NoBody, 0
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A call that the middleware cuts off (Timeout, a cancelled context) must not wait on the client's next message.
		stop := context.AfterFunc(r.Context(), func() { in.src.Close() })
		defer stop()
		h.ServeHTTP(w, r)
	})
	rec := &grpcRecorder{header: http.Header{}}
	a.wrap(answer).ServeHTTP(rec, req)
	if !c.reached { // middleware or a security scheme answered instead
		grpcFailed(ctx, out, rec)
		return
	}
	out.finish(rec.header, grpcInternal, "", nil) // a no-op unless the handler panicked
}

// reflectionCall is the reflection service's handler, reached through the middleware like any call.
func (a *API) reflectionCall(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Context().Value(grpcCallKey{}).(*grpcCall)
	if c == nil {
		return
	}
	c.reached = true
	a.serveReflection(c.out, c.in, w.Header())
}

// serveReflection answers the gRPC server reflection protocol (grpcurl, grpcui, Postman) from api.proto.
// meta holds the headers the middleware set, which go back as response metadata.
func (a *API) serveReflection(out *grpcWriter, in *grpcReader, meta http.Header) {
	desc, syms := a.fileDescriptor()
	for {
		req, code, err := in.next()
		if err == io.EOF {
			out.finish(meta, 0, "", nil)
			return
		}
		if err != nil {
			out.finish(meta, code, err.Error(), nil)
			return
		}
		if out.send(meta, a.reflectionReply(req, desc, syms)) != nil {
			return
		}
	}
}

// reflectionReply answers one grpc.reflection.v1.ServerReflectionRequest.
func (a *API) reflectionReply(req, desc []byte, syms map[string]bool) []byte {
	var host, arg string
	var which int
	for data := req; len(data) > 0; {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			break
		}
		v, rest, err := readValue(data[n:], int(tag&7))
		if err != nil {
			break
		}
		data = rest
		switch num := int(tag >> 3); {
		case num == 1:
			host = string(v.payload)
		case num >= 3 && num <= 7:
			which, arg = num, string(v.payload)
		}
	}
	b := appendLen(appendLen(nil, 1, []byte(host)), 2, req)
	switch {
	case which == 3 && arg == "api.proto", which == 4 && syms[arg]:
		return appendLen(b, 4, appendLen(nil, 1, desc))
	case which == 6 && syms[arg]: // proto3 has no extensions
		return appendLen(b, 5, appendLen(nil, 1, []byte(arg)))
	case which == 7:
		return appendLen(b, 6, appendLen(nil, 1, appendLen(nil, 1, []byte(a.GRPCService))))
	}
	return appendLen(b, 7, appendLen(appendVarintField(nil, 1, grpcNotFound), 2, []byte("not found: "+arg)))
}
