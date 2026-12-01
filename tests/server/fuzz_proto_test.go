package server_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/swiftly-headquarters/minato/server"
)

type fzMapsIO struct {
	Body pbNestedMaps
}

// fzProtoRoundTrip checks the protobuf codec on one route: a message the server decodes and answers as JSON must
// be encoded back to protobuf and decode to the same JSON, and no input may cause a 500.
func fzProtoRoundTrip(t *testing.T, api http.Handler, path string, wire []byte) {
	t.Helper()
	rec := fzDo(api, http.MethodPost, path, wire, "Content-Type", protoCT, "Accept", "application/json")
	if rec == nil {
		return
	}
	fzNoServerError(t, rec)
	if rec.Code != http.StatusOK {
		fzProblem(t, rec)
		return
	}
	first := rec.Body.Bytes()
	again := fzDo(api, http.MethodPost, path, first, "Content-Type", "application/json", "Accept", protoCT)
	if again.Code != http.StatusOK {
		t.Fatalf("a message the server produced could not be encoded: %d %s\nfrom %x", again.Code, again.Body, wire)
	}
	back := fzDo(api, http.MethodPost, path, again.Body.Bytes(), "Content-Type", protoCT, "Accept", "application/json")
	if back.Code != http.StatusOK || string(back.Body.Bytes()) != string(first) {
		t.Fatalf("round trip changed the message:\n%s\n%d %s\nfrom %x", first, back.Code, back.Body, wire)
	}
}

// FuzzProtobufNestedContainers fuzzes the protobuf codec on lists of lists and maps of lists or maps, which are
// wrapped in one-field messages on the wire.
func FuzzProtobufNestedContainers(f *testing.F) {
	f.Add([]byte("\x0a\x03\x0a\x01\x01\x0a\x00\x0a\x04\x0a\x02\x02\x03"), uint8(0))
	f.Add([]byte("\x0a\x01\x0a"), uint8(0))
	f.Add([]byte("\x0a\x02\x0a\x00"), uint8(0))
	f.Add([]byte("\x0a\x05\x0a\x03abc\x12\x00"), uint8(1))
	f.Add([]byte("\x0a\x00\x12\x00\x1a\x00"), uint8(1))
	f.Add([]byte{}, uint8(1))
	api := server.New("t", "1")
	server.Post(api, "/grid", func(_ context.Context, in *pbNestedIO) (*pbNestedIO, error) { return in, nil })
	server.Post(api, "/maps", func(_ context.Context, in *fzMapsIO) (*fzMapsIO, error) { return in, nil })
	f.Fuzz(func(t *testing.T, wire []byte, which uint8) {
		path := "/grid"
		if which%2 == 1 {
			path = "/maps"
		}
		fzProtoRoundTrip(t, api, path, wire)
	})
}
