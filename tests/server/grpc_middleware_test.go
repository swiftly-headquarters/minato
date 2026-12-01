package server_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/swiftly-headquarters/minato/server"
)

func TestGRPCReflectionGoesThroughMiddleware(t *testing.T) {
	api := server.New("t", "1")
	var paths []string
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			w.Header().Set("X-Seen", "yes")
			if r.Header.Get("Authorization") != "Bearer ok" {
				server.WriteError(w, server.NewError(http.StatusUnauthorized, "log in first"))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	srv := httptest.NewUnstartedServer(api)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	// ServerReflectionRequest{list_services: ""}
	call := func(auth string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", bytes.NewReader(frame([]byte("\x3a\x00"), 0)))
		req.Header.Set("Content-Type", grpcProto)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	status := func(resp *http.Response) string {
		if s := resp.Trailer.Get("Grpc-Status"); s != "" {
			return s
		}
		return resp.Header.Get("Grpc-Status")
	}

	if resp, _ := call(""); status(resp) != "16" {
		t.Fatalf("the middleware must refuse reflection without credentials, got status %s %v", status(resp), resp.Header)
	}
	resp, b := call("Bearer ok")
	f := readFrames(t, b)
	if status(resp) != "0" || len(f) != 1 || !bytes.Contains(f[0].msg, []byte("minato.API")) {
		t.Fatalf("an allowed reflection call lists the service: %s %+v", status(resp), f)
	}
	if resp.Header.Get("X-Seen") != "yes" {
		t.Fatalf("headers the middleware sets come back as metadata: %v", resp.Header)
	}
	if len(paths) != 2 || paths[1] != "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo" {
		t.Fatalf("the middleware sees the gRPC path of each call: %v", paths)
	}
}

func TestGRPCStreamEndsWhenMiddlewareTimeoutFires(t *testing.T) {
	api := server.New("t", "1")
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 300*time.Millisecond)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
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
			if err := send(&sText{m.Text}); err != nil {
				return err
			}
		}
	})
	srv := httptest.NewUnstartedServer(api)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/minato.API/Upper", pr)
	req.Header.Set("Content-Type", grpcJSON)
	headers := make(chan *http.Response, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Error(err)
		}
		headers <- resp
	}()
	pw.Write(frame([]byte(`{"text":"hi"}`), 0))
	resp := <-headers
	if resp == nil {
		t.FailNow()
	}
	// The client now keeps the stream open without sending: the call must still end on the timeout.
	ended := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(resp.Body)
		ended <- b
	}()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("a stream the client leaves open is still running after the middleware timeout")
	}
	if got := resp.Trailer.Get("Grpc-Status"); got != "4" {
		t.Fatalf("a call cut off by the timeout is DeadlineExceeded, got %q", got)
	}
}
