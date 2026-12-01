package server_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/swiftly-headquarters/minato/server"
)

type sNum struct {
	N int64 `json:"n" minimum:"1"`
}

type sText struct {
	Text string `json:"text"`
}

func streamAPI(t *testing.T) *httptest.Server { return streamAPIWith(t, nil) }

func streamAPIWith(t *testing.T, configure func(*http.Server)) *httptest.Server {
	t.Helper()
	api := server.New("t", "1")
	server.Get(api, "/big", func(_ context.Context, in *struct {
		Bin string `header:"X-Data-Bin"`
	}) (*struct {
		Echo string `header:"X-Echo-Bin"`
		Body sText
	}, error) {
		out := &struct {
			Echo string `header:"X-Echo-Bin"`
			Body sText
		}{Echo: in.Bin, Body: sText{strings.Repeat("a", 2000)}}
		return out, nil
	}, func(o *server.Operation) { o.OperationID = "Big" })
	server.Post(api, "/num", func(_ context.Context, in *struct{ Body sNum }) (*struct{ Body sNum }, error) { return in, nil },
		func(o *server.Operation) { o.OperationID = "Num" })
	server.Get(api, "/events", func(_ context.Context, _ *struct{}) (*struct{ Body server.SSE }, error) {
		return &struct{ Body server.SSE }{func(ctx context.Context, send func(server.SSEEvent) error) error {
			send(server.SSEEvent{Event: "a", Data: "1"})
			return send(server.SSEEvent{Event: "b", Data: "2"})
		}}, nil
	}, func(o *server.Operation) { o.OperationID = "Events" })
	server.GRPCClientStream(api, server.Operation{OperationID: "Sum"}, func(ctx context.Context, recv func() (*sNum, error)) (*sNum, error) {
		var total int64
		for {
			n, err := recv()
			if errors.Is(err, io.EOF) {
				return &sNum{N: total}, nil
			}
			if err != nil {
				return nil, err
			}
			total += n.N
		}
	})
	server.GRPCBidiStream(api, server.Operation{OperationID: "Upper"}, func(ctx context.Context, recv func() (*sText, error), send func(*sText) error) error {
		for {
			m, err := recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if m.Text == "fail" {
				return server.Error409("asked to fail")
			}
			if err := send(&sText{strings.ToUpper(m.Text)}); err != nil {
				return err
			}
		}
	})
	srv := httptest.NewUnstartedServer(api)
	srv.EnableHTTP2 = true
	if configure != nil {
		configure(srv.Config)
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

type rawFrame struct {
	flag byte
	msg  []byte
}

func readFrames(t *testing.T, b []byte) []rawFrame {
	t.Helper()
	var out []rawFrame
	for len(b) > 0 {
		if len(b) < 5 {
			t.Fatalf("truncated frame: %x", b)
		}
		n := binary.BigEndian.Uint32(b[1:5])
		out = append(out, rawFrame{b[0], b[5 : 5+n]})
		b = b[5+n:]
	}
	return out
}

func post(t *testing.T, srv *httptest.Server, method, ct string, body io.Reader, hdr ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/minato.API/"+method, body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Te", "trailers")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestGRPCResponseCompression(t *testing.T) {
	srv := streamAPI(t)
	resp, b := post(t, srv, "Big", grpcJSON, bytes.NewReader(frame(nil, 0)), "Grpc-Accept-Encoding", "identity, gzip")
	f := readFrames(t, b)
	if resp.Header.Get("Grpc-Encoding") != "gzip" || len(f) != 1 || f[0].flag != 1 {
		t.Fatalf("a large message is gzipped when the client accepts it: %v %+v", resp.Header, f)
	}
	zr, _ := gzip.NewReader(bytes.NewReader(f[0].msg))
	if plain, _ := io.ReadAll(zr); !bytes.Contains(plain, []byte(strings.Repeat("a", 2000))) {
		t.Fatalf("gunzipped: %s", plain)
	}
	resp, b = post(t, srv, "Big", grpcJSON, bytes.NewReader(frame(nil, 0)))
	if f := readFrames(t, b); resp.Header.Get("Grpc-Encoding") != "" || f[0].flag != 0 {
		t.Fatal("without grpc-accept-encoding the response is not compressed")
	}
	resp, b = post(t, srv, "Num", grpcJSON, bytes.NewReader(frame([]byte(`{"body":{"n":1}}`), 0)), "Grpc-Accept-Encoding", "gzip")
	if f := readFrames(t, b); f[0].flag != 0 {
		t.Fatalf("a small message is not worth compressing: %+v", f)
	}
}

func TestGRPCBinaryMetadata(t *testing.T) {
	srv := streamAPI(t)
	resp, _ := post(t, srv, "Big", grpcJSON, bytes.NewReader(frame(nil, 0)), "X-Data-Bin", "AAEC")
	if got := resp.Header.Get("X-Echo-Bin"); got != "AAEC" {
		t.Fatalf("-bin metadata reaches the handler and handler headers become metadata: %q", got)
	}
}

func TestGRPCWebText(t *testing.T) {
	srv := streamAPI(t)

	f := frame([]byte(`{"body":{"n":7}}`), 0)
	body := base64.StdEncoding.EncodeToString(f[:4]) + base64.StdEncoding.EncodeToString(f[4:])
	resp, b := post(t, srv, "Num", "application/grpc-web-text+json", strings.NewReader(body))
	raw, err := io.ReadAll(&chunkedBase64{b})
	if err != nil {
		t.Fatalf("response is not base64: %v %q", err, b)
	}
	frames := readFrames(t, raw)
	if resp.Header.Get("Content-Type") != "application/grpc-web-text+json" || len(frames) != 2 || string(frames[0].msg) != `{"body":{"n":7}}` ||
		frames[1].flag != 0x80 || string(frames[1].msg) != "grpc-status:0\r\n" {
		t.Fatalf("%v %q", resp.Header, raw)
	}
}

type chunkedBase64 struct{ b []byte }

func (c *chunkedBase64) Read(p []byte) (int, error) {
	if len(c.b) == 0 {
		return 0, io.EOF
	}
	var out [3]byte
	n, err := base64.StdEncoding.Decode(out[:], c.b[:4])
	c.b = c.b[4:]
	return copy(p, out[:n]), err
}

func TestGRPCStatusDetails(t *testing.T) {
	srv := streamAPI(t)
	resp, _ := post(t, srv, "Num", grpcJSON, bytes.NewReader(frame([]byte(`{"body":{"n":0}}`), 0)))
	raw, err := base64.RawStdEncoding.DecodeString(resp.Header.Get("Grpc-Status-Details-Bin"))
	if err != nil || resp.Header.Get("Grpc-Status") != "3" {
		t.Fatalf("%v %v", err, resp.Header)
	}
	st := parseWire(t, raw)
	if st[0].num != 1 || st[0].v != 3 || st[1].num != 2 || !strings.Contains(string(st[1].b), "body.n") || st[2].num != 3 {
		t.Fatalf("status: %+v", st)
	}
	anyMsg := parseWire(t, st[2].b)
	violation := parseWire(t, parseWire(t, anyMsg[1].b)[0].b)
	if string(anyMsg[0].b) != "type.googleapis.com/google.rpc.BadRequest" || string(violation[0].b) != "body.n" || !strings.Contains(string(violation[1].b), ">= 1") {
		t.Fatalf("details: %q %+v", anyMsg[0].b, violation)
	}
	if resp, _ := post(t, srv, "Nope", grpcJSON, bytes.NewReader(frame(nil, 0))); resp.Header.Get("Grpc-Status-Details-Bin") != "" {
		t.Fatal("an error without validation problems has no details")
	}
}

func TestGRPCServerStreamFromSSE(t *testing.T) {
	srv := streamAPI(t)
	resp, b := post(t, srv, "Events", grpcJSON, bytes.NewReader(frame(nil, 0)))
	f := readFrames(t, b)
	if resp.Trailer.Get("Grpc-Status") != "0" || len(f) != 2 || string(f[0].msg) != `{"data":"1","event":"a"}` || string(f[1].msg) != `{"data":"2","event":"b"}` {
		t.Fatalf("%v %+v", resp.Trailer, f)
	}
}

func TestGRPCClientStream(t *testing.T) {
	srv := streamAPI(t)
	var body []byte
	for _, n := range []string{"1", "2", "3"} {
		body = append(body, frame([]byte(`{"n":`+n+`}`), 0)...)
	}
	resp, b := post(t, srv, "Sum", grpcJSON, bytes.NewReader(body))
	if f := readFrames(t, b); resp.Trailer.Get("Grpc-Status") != "0" || len(f) != 1 || string(f[0].msg) != `{"n":6}` {
		t.Fatalf("%v %q", resp.Trailer, b)
	}
	resp, _ = post(t, srv, "Sum", grpcJSON, bytes.NewReader(append(frame([]byte(`{"n":1}`), 0), frame([]byte(`{"n":0}`), 0)...)))
	if resp.Header.Get("Grpc-Status") != "3" || !strings.Contains(resp.Header.Get("Grpc-Message"), "message.n") {
		t.Fatalf("each message is validated: %v", resp.Header)
	}
}

func TestGRPCBidiStream(t *testing.T) {

	srv := streamAPIWith(t, func(s *http.Server) { s.ReadTimeout = 100 * time.Millisecond })
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", srv.URL+"/minato.API/Upper", pr)
	req.Header.Set("Content-Type", grpcJSON)
	done := make(chan *http.Response)
	go func() {
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Error(err)
		}
		done <- resp
	}()
	pw.Write(frame([]byte(`{"text":"hi"}`), 0))
	resp := <-done
	var prefix [5]byte
	io.ReadFull(resp.Body, prefix[:])
	msg := make([]byte, binary.BigEndian.Uint32(prefix[1:]))
	io.ReadFull(resp.Body, msg)
	if string(msg) != `{"text":"HI"}` {
		t.Fatalf("first reply before the client is done: %q", msg)
	}
	time.Sleep(300 * time.Millisecond)
	pw.Write(frame([]byte(`{"text":"yo"}`), 0))
	io.ReadFull(resp.Body, prefix[:])
	msg = make([]byte, binary.BigEndian.Uint32(prefix[1:]))
	io.ReadFull(resp.Body, msg)
	if string(msg) != `{"text":"YO"}` {
		t.Fatalf("a message after ReadTimeout still arrives: %q", msg)
	}
	pw.Write(frame([]byte(`{"text":"fail"}`), 0))
	pw.Close()
	io.ReadAll(resp.Body)
	if resp.Trailer.Get("Grpc-Status") != "10" || resp.Trailer.Get("Grpc-Message") != "asked to fail" {
		t.Fatalf("a handler error after messages is a trailer status: %v", resp.Trailer)
	}
}

func TestGRPCReflectionListsTheService(t *testing.T) {
	srv := streamAPI(t)
	req, _ := http.NewRequest("POST", srv.URL+"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", bytes.NewReader(append(frame([]byte("\x3a\x00"), 0), frame([]byte("\x22\x0eminato.API.Sum"), 0)...)))
	req.Header.Set("Content-Type", grpcProto)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	f := readFrames(t, b)
	if resp.Trailer.Get("Grpc-Status") != "0" || len(f) != 2 || !bytes.Contains(f[0].msg, []byte("minato.API")) {
		t.Fatalf("%v %q", resp.Trailer, b)
	}
	for _, want := range []string{"api.proto", "proto3", "Sum", "Upper", "sNum"} {
		if !bytes.Contains(f[1].msg, []byte(want)) {
			t.Errorf("the file descriptor lacks %q", want)
		}
	}
}

func TestGRPCBidiStreamOverHTTP1(t *testing.T) {
	api := streamAPI(t).Config.Handler
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	body := append(frame([]byte(`{"text":"hi"}`), 0), frame([]byte(`{"text":"there"}`), 0)...)
	resp, b := post(t, srv, "Upper", "application/grpc-web+json", bytes.NewReader(body))
	if resp.ProtoMajor != 1 {
		t.Fatalf("the test must run over HTTP/1.1, got %s", resp.Proto)
	}
	f := readFrames(t, b)
	if len(f) != 3 || string(f[0].msg) != `{"text":"HI"}` || string(f[1].msg) != `{"text":"THERE"}` || f[2].flag != 0x80 || string(f[2].msg) != "grpc-status:0\r\n" {
		t.Fatalf("both messages are answered and the call ends OK: %q", b)
	}
}
