package server_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/swiftly-headquarters/minato/server"
)

var fzProtoIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// FuzzRegistration registers operations with fuzzed IDs and text. Registration must not panic, a second operation
// with the same OperationID must panic with the framework's own message, and the generated documents must be
// valid: JSON for the spec, and proto identifiers for every rpc.
func FuzzRegistration(f *testing.F) {
	f.Add("getUser", "Get a user", "Long text.")
	f.Add("", "", "")
	f.Add("1st-thing", "x", "")
	f.Add("ünïcode_name", "\x00", "tab\tand\nnewline")
	f.Add("-", "a", "b")
	f.Add("get user/by id", "sum", "d")
	f.Fuzz(func(t *testing.T, opID, summary, description string) {
		api := server.New("fuzz", "1")
		op := func(o *server.Operation) { o.OperationID, o.Summary, o.Description = opID, summary, description }
		server.Get(api, "/x/{id}", fzPetGet, op)
		if opID != "" {
			func() {
				defer func() {
					r := recover()
					if r == nil {
						t.Fatalf("two operations with OperationID %q must panic", opID)
					}
					if msg, _ := r.(string); !strings.HasPrefix(msg, "minato:") {
						t.Fatalf("the panic %v is not the framework's own", r)
					}
				}()
				server.Get(api, "/y/{id}", fzPetGet, op)
			}()
		}
		spec, err := api.SpecJSON()
		if err != nil || !json.Valid(spec) {
			t.Fatalf("spec is not valid JSON: %v\n%s", err, spec)
		}
		if _, err := api.SpecYAML(); err != nil {
			t.Fatalf("spec YAML: %v", err)
		}
		for _, line := range strings.Split(api.ProtoFile(), "\n") {
			rest, ok := strings.CutPrefix(line, "  rpc ")
			if !ok {
				continue
			}
			name, _, _ := strings.Cut(rest, "(")
			if !fzProtoIdent.MatchString(name) {
				t.Fatalf("rpc name %q is not a proto identifier", name)
			}
		}
	})
}
