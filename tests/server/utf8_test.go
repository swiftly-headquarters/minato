package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/swiftly-headquarters/minato/server"
)

type utf8In struct {
	Q string `query:"q"`
	H string `header:"X-H"`
	C string `cookie:"c"`
}

func TestInvalidUTF8IsRefusedNotRewritten(t *testing.T) {
	api := server.New("t", "1")
	server.Get(api, "/echo/{p}", func(_ context.Context, in *struct {
		P string `path:"p"`
		utf8In
	}) (*struct{ Body string }, error) {
		return &struct{ Body string }{in.P + in.Q + in.H + in.C}, nil
	})
	server.Post(api, "/body", func(_ context.Context, in *struct{ Body struct{ S string } }) (*struct{ Body string }, error) {
		return &struct{ Body string }{in.Body.S}, nil
	})

	for name, c := range map[string]struct {
		target string
		hdr    []string
		loc    string
	}{
		"query":  {"/echo/a?q=%ff", nil, "query.q"},
		"path":   {"/echo/%ff", nil, "path.p"},
		"header": {"/echo/a", []string{"X-H", "\xff"}, "header.X-H"},
		// No cookie case: net/http drops a cookie with invalid bytes while parsing, so none gets bound.
	} {
		rec := call(api, "GET", c.target, "", c.hdr...)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.loc) || !strings.Contains(rec.Body.String(), "UTF-8") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := call(api, "GET", "/echo/%C3%A9?q=%C3%A9", "", "X-H", "é"); rec.Code != 200 {
		t.Errorf("valid multi-byte text must still work: %d %s", rec.Code, rec.Body)
	}

	rec := call(api, "POST", "/body", "{\"S\":\"a\xffb\"}", "Content-Type", "application/json")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "UTF-8") {
		t.Errorf("a JSON body with invalid UTF-8 must be refused, not rewritten: %d %s", rec.Code, rec.Body)
	}
	if rec := call(api, "POST", "/body", `{"S":"é"}`, "Content-Type", "application/json"); rec.Code != 200 {
		t.Errorf("valid JSON still works: %d %s", rec.Code, rec.Body)
	}
}
