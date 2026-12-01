package server_test

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/swiftly-headquarters/minato/server"
)

func TestDocsPage(t *testing.T) {
	api := server.New(`Pets </title><script>alert(1)</script>`, "2.0")
	server.Get(api, "/pets/{id}", func(ctx context.Context, in *struct {
		ID int `path:"id"`
	}) (*empty, error) {
		return nil, nil
	}, func(o *server.Operation) { o.Summary = "</script><script>alert(2)</script>" })

	rec := call(api, "GET", "/docs", "")
	page := rec.Body.String()
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}

	if strings.Count(strings.ToLower(page), "</script") != 4 {
		t.Fatalf("the page must hold exactly the theme, spec, protocols and app scripts; something in the spec closed one:\n%.400s", page)
	}
	if !strings.Contains(page, "<title>Pets &lt;/title&gt;&lt;script&gt;alert(1)&lt;/script&gt; · API Reference</title>") {
		t.Errorf("the title is not escaped")
	}
	if m := regexp.MustCompile(`(?:src|href)="https?://|url\(https?://`).FindString(page); m != "" {
		t.Errorf("the page loads %q from the network; it must work offline", m)
	}

	spec := page[strings.Index(page, `id="minato-spec">`)+len(`id="minato-spec">`):]
	spec = spec[:strings.Index(spec, "</script>")]
	var doc struct {
		Paths map[string]map[string]struct{ Summary string }
	}
	if err := json.Unmarshal([]byte(spec), &doc); err != nil || doc.Paths["/pets/{id}"]["get"].Summary != "</script><script>alert(2)</script>" {
		t.Fatalf("the inline spec does not decode to the API's spec: %v %+v", err, doc)
	}

	server.Get(api, "/later", noop)
	if !strings.Contains(call(api, "GET", "/docs", "").Body.String(), `"/later"`) {
		t.Error("the page is built on each request, so a route added later shows")
	}
}

func TestDocsDataListsGRPCMethodsAndMCPTools(t *testing.T) {
	api := server.New("Pets", "1")
	api.GRPCService = "pets.v1.Pets"
	server.Get(api, "/pets/{id}", fzPetGet, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP, o.Security = "getPet", "Get a pet", true, nil
	})
	server.GRPCServerStream(api, server.Operation{OperationID: "Count", Summary: "Count up"},
		func(ctx context.Context, in *sNum, send func(*sNum) error) error { return nil })
	server.GRPCBidiStream(api, server.Operation{OperationID: "Upper"},
		func(ctx context.Context, recv func() (*sText, error), send func(*sText) error) error { return nil })

	rec := call(api, "GET", "/docs.json", "")
	var d struct {
		GRPC struct {
			Service string
			Package string
			Methods []struct {
				Name, Kind, Route, Operation, Request, Response string
			}
			Messages []struct {
				Name   string
				Fields []struct {
					Name, Type string
					Number     int
				}
			}
		}
		MCP struct {
			Path     string
			Sessions bool
			Tools    []struct {
				Name, Route string
				InputSchema map[string]any
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || rec.Code != 200 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
	}
	if d.GRPC.Service != "pets.v1.Pets" || d.GRPC.Package != "pets.v1" {
		t.Fatalf("service: %+v", d.GRPC)
	}
	kinds := map[string]string{}
	for _, m := range d.GRPC.Methods {
		kinds[m.Name] = m.Kind
	}
	if kinds["GetPet"] != "unary" || kinds["Count"] != "server" || kinds["Upper"] != "bidi" || len(kinds) != 3 {
		t.Fatalf("methods: %v", kinds)
	}
	for _, m := range d.GRPC.Methods {
		if (m.Name == "GetPet") != (m.Route == "GET /pets/{id}" && m.Operation == "getPet") {
			t.Errorf("only a route has a REST route: %+v", m)
		}
		found := false
		for _, msg := range d.GRPC.Messages {
			found = found || msg.Name == m.Request
		}
		if !found {
			t.Errorf("method %s names a request message %q that is not listed", m.Name, m.Request)
		}
	}
	if d.MCP.Path != "/mcp" || len(d.MCP.Tools) != 1 || d.MCP.Tools[0].Name != "getPet" || d.MCP.Tools[0].Route != "GET /pets/{id}" || d.MCP.Tools[0].InputSchema["type"] != "object" {
		t.Fatalf("mcp: %+v", d.MCP)
	}

	page := call(api, "GET", "/docs", "").Body.String()
	if !strings.Contains(page, `id="minato-protocols">{"grpc":`) || !strings.Contains(page, `"getPet"`) {
		t.Error("the docs page must carry the same data inline")
	}

	plain := server.New("Plain", "1")
	server.Get(plain, "/x", noop)
	plainData := call(plain, "GET", "/docs.json", "").Body.String()
	if !strings.Contains(plainData, `"grpc"`) || strings.Contains(plainData, `"mcp"`) {
		t.Errorf("an API without MCP tools has no mcp section: %s", plainData)
	}
	plain.DisableGRPC = true
	if got := call(plain, "GET", "/docs.json", "").Body.String(); got != "{}" {
		t.Errorf("with gRPC off and no tools there is nothing to add: %s", got)
	}
}
