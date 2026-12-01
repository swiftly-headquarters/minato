package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/swiftly-headquarters/minato/server"
)

const (
	fzWebProto = "application/grpc-web+proto"
	fzWebJSON  = "application/grpc-web+json"
	fzWebText  = "application/grpc-web-text+json"
)

// fzWebStatus reads the grpc-status of a gRPC-web trailer frame.
func fzWebStatus(trailer []byte) string {
	_, rest, ok := strings.Cut(string(trailer), "grpc-status:")
	if !ok {
		return ""
	}
	code, _, _ := strings.Cut(rest, "\r")
	return code
}

// FuzzGRPCFraming sends arbitrary bytes as the request body of a unary call, in each codec and with or without
// a gzip flag. Every answer must end with a status, and a success must hold exactly one message.
func FuzzGRPCFraming(f *testing.F) {
	msg := func(flag byte, s string) []byte { return frame([]byte(s), flag) }
	f.Add(msg(0, "\x0a\x03Ada"), uint8(0), false)
	f.Add(msg(0, `{"body":{"id":1}}`), uint8(1), false)
	f.Add(msg(1, "not gzip"), uint8(1), true)
	f.Add(append(msg(0, "{}"), msg(0, "{}")...), uint8(1), false)
	f.Add([]byte{0, 0xff, 0xff, 0xff, 0xff}, uint8(1), false)
	f.Add([]byte{}, uint8(2), false)
	f.Add(msg(0, `{"body":{"id":1}}`), uint8(3), false)
	f.Add([]byte("AAAAAAAA"), uint8(4), false)
	api := pbAPI()
	f.Fuzz(func(t *testing.T, raw []byte, codec uint8, gzip bool) {
		ct := []string{grpcProto, grpcJSON, fzWebProto, fzWebJSON, fzWebText}[codec%5]
		hdr := []string{"Content-Type", ct}
		if gzip {
			hdr = append(hdr, "Grpc-Encoding", "gzip")
		}
		rec := fzDo(api, "POST", "/minato.API/PostBig", raw, hdr...)
		if rec == nil {
			return
		}
		if rec.Code != 200 {
			t.Fatalf("gRPC answers 200 with a status, got %d", rec.Code)
		}
		body := rec.Body.Bytes()
		if codec%5 == 4 {
			decoded, ok := fzBase64Chunks(body)
			if !ok {
				t.Fatalf("grpc-web-text answer is not base64: %q", body)
			}
			body = decoded
		}
		frames, ok := fzFrames(body)
		if !ok {
			t.Fatalf("answer is not whole frames: %x", body)
		}
		web := strings.HasPrefix(ct, "application/grpc-web")
		var status string
		msgs := frames
		if web && len(frames) > 0 {
			last := frames[len(frames)-1]
			if last.flag != 0x80 {
				t.Fatalf("grpc-web answer must end with a trailer frame: %x", body)
			}
			status, msgs = fzWebStatus(last.msg), frames[:len(frames)-1]
		} else {
			status = fzStatus(rec)
		}
		if status == "" {
			t.Fatalf("answer without a grpc-status: %x", body)
		}
		for _, m := range msgs {
			if m.flag != 0 {
				t.Fatalf("a reply message is compressed though the client did not accept gzip")
			}
		}
		if status == "0" && len(msgs) != 1 {
			t.Fatalf("a successful unary call answers exactly one message, got %d", len(msgs))
		}
		if status != "0" && len(msgs) != 0 {
			t.Fatalf("a failed call carries %d messages", len(msgs))
		}
	})
}

// FuzzGRPCHeaders fuzzes the Grpc-Timeout, Grpc-Encoding and metadata headers of a call.
func FuzzGRPCHeaders(f *testing.F) {
	for _, s := range []string{"", "1S", "0S", "99999999H", "5m", "x", "1n", "00000000001S", "-1S", "1x"} {
		f.Add(s, "", "")
	}
	f.Add("", "gzip", "")
	f.Add("", "br", "")
	f.Add("", "identity", "")
	f.Add("", "", "AAEC")
	f.Add("", "", "!!")
	api := newGRPCEnv().api
	f.Fuzz(func(t *testing.T, timeout, encoding, bin string) {
		hdr := []string{"Content-Type", grpcJSON, "Grpc-Timeout", timeout, "Grpc-Encoding", encoding, "X-Trace-Bin", bin}
		rec := fzDo(api, "POST", "/minato.API/GetCtxcheck", frame([]byte("{}"), 0), hdr...)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		switch status := fzStatus(rec); status {
		case "0", "3", "4", "12":
		default:
			t.Fatalf("grpc status %q for timeout %q, encoding %q", status, timeout, encoding)
		}
	})
}

// FuzzGRPCPathValues sends arbitrary strings as a path parameter over gRPC. A success must reach the handler
// with exactly that string, and a dot segment must never reach a handler through path cleaning.
func FuzzGRPCPathValues(f *testing.F) {
	for _, w := range []string{"ada", "a/b c", "100%", "x?y#z", "é", "..%2F", ".", "..", "", "%", "a\x00b"} {
		f.Add(w)
	}
	api := newGRPCEnv().api
	f.Fuzz(func(t *testing.T, word string) {
		if !utf8.ValidString(word) {
			return // JSON cannot carry invalid UTF-8; the codec is not what is under test here
		}
		msg, _ := json.Marshal(map[string]string{"word": word})
		rec := fzDo(api, "POST", "/minato.API/GetEchoByWord", frame(msg, 0), "Content-Type", grpcJSON)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		status := fzStatus(rec)
		if word == "" && status != "3" {
			t.Fatalf("an empty path value must be InvalidArgument, got %q", status)
		}
		if (word == "." || word == "..") && status == "0" {
			t.Fatalf("the dot segment %q reached a handler", word)
		}
		if status != "0" {
			return
		}
		frames, ok := fzFrames(rec.Body.Bytes())
		if !ok || len(frames) != 1 {
			t.Fatalf("a success is one message: %x", rec.Body.Bytes())
		}
		var out struct {
			Body struct {
				Name string `json:"name"`
			} `json:"body"`
		}
		if err := json.Unmarshal(frames[0].msg, &out); err != nil || out.Body.Name != word {
			t.Fatalf("the handler got %q for %q: %v", out.Body.Name, word, err)
		}
	})
}

// FuzzGRPCReflection sends arbitrary bytes to the reflection service. Every request frame gets one reply, and
// each reply is a valid protobuf message.
func FuzzGRPCReflection(f *testing.F) {
	f.Add(frame([]byte("\x3a\x00"), 0))
	f.Add(frame([]byte("\x22\x0eminato.API.Sum"), 0))
	f.Add(frame([]byte("\x1a\x0eapi.proto"), 0))
	f.Add(frame([]byte("\x2a\x00"), 0))
	f.Add(append(frame([]byte("\x3a\x00"), 0), frame([]byte("\x22\x00"), 0)...))
	f.Add([]byte{0, 0, 0, 0, 0x04, 0x3a, 0x00})
	f.Add([]byte{})
	api := newGRPCEnv().api
	f.Fuzz(func(t *testing.T, raw []byte) {
		rec := fzDo(api, "POST", "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", raw, "Content-Type", grpcProto)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		status := fzStatus(rec)
		if status == "" {
			t.Fatalf("reflection answer without a status")
		}
		requests, wholeRequests := fzFrames(raw)
		replies, wholeReplies := fzFrames(rec.Body.Bytes())
		if !wholeReplies {
			t.Fatalf("reflection replies are not whole frames: %x", rec.Body.Bytes())
		}
		for _, r := range replies {
			parseWire(t, r.msg)
		}
		if status == "0" && (!wholeRequests || len(replies) != len(requests)) {
			t.Fatalf("%d requests (whole: %v) got %d replies with status 0", len(requests), wholeRequests, len(replies))
		}
	})
}

// fzStreamAPI has one method of each stream kind. Counts are capped so a fuzzed number cannot run long.
func fzStreamAPI() *server.API {
	api := server.New("t", "1")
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
	server.GRPCServerStream(api, server.Operation{OperationID: "Count"}, func(ctx context.Context, in *sNum, send func(*sNum) error) error {
		for i := int64(1); i <= min(in.N, 20); i++ {
			if err := send(&sNum{N: i}); err != nil {
				return err
			}
		}
		return nil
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
			if err := send(&sText{strings.ToUpper(m.Text)}); err != nil {
				return err
			}
		}
	})
	return api
}

// FuzzGRPCStreams sends arbitrary message frames to client, server and bidirectional stream methods.
func FuzzGRPCStreams(f *testing.F) {
	num := func(s string) []byte { return frame([]byte(s), 0) }
	f.Add(uint8(0), append(num(`{"n":1}`), num(`{"n":2}`)...))
	f.Add(uint8(0), num(`{"n":0}`))
	f.Add(uint8(0), []byte{})
	f.Add(uint8(1), num(`{"n":3}`))
	f.Add(uint8(1), num(`{"n":1000000000}`))
	f.Add(uint8(2), append(num(`{"text":"hi"}`), num(`{"text":"yo"}`)...))
	f.Add(uint8(2), num(`{"text":5}`))
	f.Add(uint8(2), num(`nope`))
	api := fzStreamAPI()
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		method := []string{"Sum", "Count", "Upper"}[which%3]
		rec := fzDo(api, "POST", "/minato.API/"+method, raw, "Content-Type", grpcJSON)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		status := fzStatus(rec)
		if status == "" {
			t.Fatalf("%s: stream answer without a status", method)
		}
		requests, wholeRequests := fzFrames(raw)
		replies, wholeReplies := fzFrames(rec.Body.Bytes())
		if !wholeReplies {
			t.Fatalf("%s: replies are not whole frames", method)
		}
		for _, r := range replies {
			if r.flag != 0 || !json.Valid(r.msg) {
				t.Fatalf("%s: a stream message is not JSON: %q", method, r.msg)
			}
		}
		if status != "0" {
			return
		}
		if !wholeRequests {
			t.Fatalf("%s: a truncated request succeeded", method)
		}
		switch method {
		case "Sum":
			if len(replies) != 1 {
				t.Fatalf("Sum answers one message, got %d", len(replies))
			}
		case "Count":
			if len(replies) > 20 {
				t.Fatalf("Count sent %d messages past its cap", len(replies))
			}
		case "Upper":
			if len(replies) != len(requests) {
				t.Fatalf("Upper echoes each of %d messages, got %d replies", len(requests), len(replies))
			}
		}
	})
}
