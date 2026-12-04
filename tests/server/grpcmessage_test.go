package server_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/swiftly-headquarters/minato/server"
)

func TestGRPCMessageCutKeepsUTF8(t *testing.T) {
	api := server.New("t", "1")
	server.Get(api, "/boom", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, server.NewError(404, "x"+strings.Repeat("é", 1500))
	})
	srv := httptest.NewServer(api)
	defer srv.Close()

	res := grpcCall(t, srv, "GetBoom", "application/grpc-web+json", []byte(`{}`))
	if res.status != "5" {
		t.Fatalf("%+v", res)
	}
	if !utf8.ValidString(res.message) || len(res.message) > 2000 || !strings.HasSuffix(res.message, "é") {
		t.Errorf("message cut inside a character or not cut: %d bytes, valid=%v", len(res.message), utf8.ValidString(res.message))
	}
}
