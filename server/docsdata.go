package server

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
)

type docsField struct {
	Name   string `json:"name"`
	JSON   string `json:"json"`
	Type   string `json:"type"`
	Label  string `json:"label,omitempty"`
	Map    bool   `json:"map,omitempty"`
	Number int    `json:"number"`
	Note   string `json:"note,omitempty"`
}

type docsMessage struct {
	Name   string      `json:"name"`
	Fields []docsField `json:"fields"`
}

type docsRPC struct {
	Name        string                `json:"name"`
	Kind        string                `json:"kind"`
	Route       string                `json:"route,omitempty"`
	Operation   string                `json:"operation,omitempty"`
	Summary     string                `json:"summary,omitempty"`
	Description string                `json:"description,omitempty"`
	Security    []map[string][]string `json:"security,omitempty"`
	Request     string                `json:"request"`
	Response    string                `json:"response"`
}

type docsGRPC struct {
	Service  string        `json:"service"`
	Package  string        `json:"package,omitempty"`
	Methods  []docsRPC     `json:"methods"`
	Messages []docsMessage `json:"messages"`
}

type docsMCP struct {
	Path     string           `json:"path"`
	Sessions bool             `json:"sessions"`
	Tools    []map[string]any `json:"tools"`
}

type docsData struct {
	GRPC *docsGRPC `json:"grpc,omitempty"`
	MCP  *docsMCP  `json:"mcp,omitempty"`
}

func (a *API) docsData() docsData {
	var d docsData
	if !a.DisableGRPC && len(a.grpcMethods) > 0 {
		pkg, _, rpcs, msgs := a.protoSpec()
		g := &docsGRPC{Service: a.GRPCService, Package: pkg, Methods: []docsRPC{}, Messages: []docsMessage{}}
		for _, r := range rpcs {
			m := a.grpcMethods[r.name]
			rpc := docsRPC{
				Name: r.name, Kind: "unary", Summary: m.op.Summary, Description: m.op.Description,
				Security: m.op.Security, Request: r.req, Response: r.resp,
			}
			switch {
			case r.clientStream && r.serverStream:
				rpc.Kind = "bidi"
			case r.clientStream:
				rpc.Kind = "client"
			case r.serverStream:
				rpc.Kind = "server"
			}
			if m.native == nil {
				rpc.Route, rpc.Operation = m.op.Method+" "+m.op.Path, m.op.OperationID
			}
			g.Methods = append(g.Methods, rpc)
		}
		for _, m := range msgs {
			dm := docsMessage{Name: m.name, Fields: []docsField{}}
			for _, f := range m.fields {
				dm.Fields = append(dm.Fields, docsField{
					Name: f.ident, JSON: f.json, Type: f.typ, Label: f.label, Map: f.isMap, Number: f.num,
					Note: strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(f.note), "//")),
				})
			}
			g.Messages = append(g.Messages, dm)
		}
		d.GRPC = g
	}
	if a.MCPPath != "" && len(a.mcpTools) > 0 {
		m := &docsMCP{Path: a.MCPPath, Sessions: a.MCPSessionTTL > 0, Tools: []map[string]any{}}
		for _, name := range slices.Sorted(maps.Keys(a.mcpTools)) {
			tm := a.mcpTools[name]
			t := a.mcpTool(tm)
			t["route"] = tm.op.Method + " " + tm.op.Path
			if len(tm.op.Security) > 0 {
				t["security"] = tm.op.Security
			}
			m.Tools = append(m.Tools, t)
		}
		d.MCP = m
	}
	return d
}

func (a *API) serveDocsData(w http.ResponseWriter, r *http.Request) {
	b, err := json.Marshal(a.docsData())
	if err != nil {
		WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}
