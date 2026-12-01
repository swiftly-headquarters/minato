package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fzHost is the Host of every fuzzed request. The MCP Origin check compares against it.
const fzHost = "example.com"

// fzDo sends one request straight to h, without a socket. It returns nil when the HTTP client cannot send
// the input at all (a target or a header value it refuses), so the fuzzer skips that input: a failure must
// come from the server, not from building the request.
func fzDo(h http.Handler, method, target string, body []byte, hdr ...string) *httptest.ResponseRecorder {
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Host = fzHost
	for i := 0; i+1 < len(hdr); i += 2 {
		if !fzHeaderValue(hdr[i+1]) {
			return nil
		}
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// fzHeaderValue reports whether s can be sent as a header value: no control characters but tab.
func fzHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

// fzNoServerError fails on a 500, the framework's own answer to a panic or an unexpected error. The fuzz
// handlers return errors only on purpose, so a 500 is a bug.
func fzNoServerError(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("500: %s", rec.Body)
	}
}

// fzProblem checks that a failed answer is an RFC 9457 problem whose status matches the HTTP status.
func fzProblem(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("status %d must be a problem, got Content-Type %q: %s", rec.Code, ct, rec.Body)
	}
	var p struct {
		Status int `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Status != rec.Code {
		t.Fatalf("status %d with a problem body that disagrees: %v %s", rec.Code, err, rec.Body)
	}
}

// fzFrame is one gRPC message frame: a flag byte, then a length-prefixed message.
type fzFrame struct {
	flag byte
	msg  []byte
}

// fzFrames splits b into frames. ok is false when b is not a whole number of frames.
func fzFrames(b []byte) ([]fzFrame, bool) {
	var out []fzFrame
	for len(b) > 0 {
		if len(b) < 5 {
			return out, false
		}
		n := uint64(binary.BigEndian.Uint32(b[1:5]))
		if n > uint64(len(b)-5) {
			return out, false
		}
		out = append(out, fzFrame{b[0], b[5 : 5+n]})
		b = b[5+n:]
	}
	return out, true
}

// fzStatus is the grpc-status of a call: a header when nothing was streamed yet, else a trailer.
func fzStatus(rec *httptest.ResponseRecorder) string {
	if s := rec.Header().Get("Grpc-Status"); s != "" {
		return s
	}
	return rec.Header().Get(http.TrailerPrefix + "Grpc-Status")
}

// fzBase64Chunks decodes concatenated padded base64 chunks, as grpc-web-text writes them.
func fzBase64Chunks(b []byte) ([]byte, bool) {
	var out []byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, false
		}
		var q [3]byte
		n, err := base64.StdEncoding.Decode(q[:], b[:4])
		if err != nil {
			return nil, false
		}
		out = append(out, q[:n]...)
		b = b[4:]
	}
	return out, true
}

func fzNonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func fzOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// fzMuxAnswer reports whether a status is one the ServeMux gives before any route runs: a redirect that cleans
// the path, a 404 or a 405.
func fzMuxAnswer(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
		http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	}
	return false
}
