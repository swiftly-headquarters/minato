package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/swiftly-headquarters/minato/server"
)

type fzAddr struct {
	City string `json:"city" minLength:"1" maxLength:"20"`
	Zip  *int32 `json:"zip" minimum:"0"`
}

type fzUser struct {
	Name   string                  `json:"name" minLength:"1" maxLength:"16"`
	Role   string                  `json:"role" enum:"admin,member"`
	Age    int                     `json:"age" minimum:"0" maximum:"150"`
	Tags   []string                `json:"tags" maxItems:"4"`
	Addr   *fzAddr                 `json:"addr"`
	Limits map[string]int64        `json:"limits"`
	Score  float64                 `json:"score"`
	Note   server.Nullable[string] `json:"note" maxLength:"8"`
}

type fzUserIn struct{ Body fzUser }
type fzUserOut struct{ Body fzUser }

func fzNormalize(u fzUser) fzUser {
	u.Tags = fzNonNil(u.Tags)
	if u.Limits == nil {
		u.Limits = map[string]int64{}
	}
	return u
}

// fzPatch uses Optional and Nullable, and a Validate hook that needs at least one field.
type fzPatch struct {
	Name server.Optional[string] `json:"name" minLength:"1" maxLength:"16"`
	Note server.Nullable[string] `json:"note" maxLength:"8"`
}

func (b *fzPatch) Validate(context.Context) []error {
	if !b.Name.Set && !b.Note.Set {
		return []error{server.FieldError("body", "send name or note")}
	}
	return nil
}

type fzPatchIn struct {
	ID   int64 `path:"id" minimum:"1"`
	Body fzPatch
}

type fzPatchOut struct{ Body fzPatch }

func fzRESTAPI() *server.API {
	api := server.New("fuzz", "1")
	server.Post(api, "/users", func(_ context.Context, in *fzUserIn) (*fzUserOut, error) {
		return &fzUserOut{Body: fzNormalize(in.Body)}, nil
	})
	server.Patch(api, "/users/{id}", func(_ context.Context, in *fzPatchIn) (*fzPatchOut, error) {
		return &fzPatchOut{Body: in.Body}, nil
	})
	return api
}

// FuzzRESTBody feeds arbitrary JSON to a route with nested types, enums, limits, nullable and optional
// fields and a Validate hook. A 200 must be an answer the server accepts again, unchanged.
func FuzzRESTBody(f *testing.F) {
	for _, s := range []string{
		`{"name":"Ada","role":"admin","age":36,"tags":["x"],"addr":{"city":"Paris","zip":75001},"limits":{"a":1},"score":1.5,"note":null}`,
		`{"name":"x","role":"member","addr":null,"limits":null,"note":"abcdefghi"}`,
		`{"name":"","role":"root","age":-1,"tags":[1,null]}`,
		`{"name":"Ada","note":"ok"}`,
		`{"name":"Ada"} trailing`, `{"name":"\u0000\ud800"}`, `{"age":1e400}`, `{"score":-0}`,
		`{"tags":[[1]],"limits":{"x":[]}}`, `{"name":"Ada","tags":null}`, `[]`, `null`, `"x"`, `{`, ``,
	} {
		f.Add(s, uint8(0))
		f.Add(s, uint8(1))
	}
	api := fzRESTAPI()
	f.Fuzz(func(t *testing.T, body string, which uint8) {
		method, target := http.MethodPost, "/users"
		if which%2 == 1 {
			method, target = http.MethodPatch, "/users/7"
		}
		rec := fzDo(api, method, target, []byte(body), "Content-Type", "application/json")
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		switch rec.Code {
		case http.StatusOK:
			if method == http.MethodPost {
				again := fzDo(api, method, target, rec.Body.Bytes(), "Content-Type", "application/json")
				if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), rec.Body.Bytes()) {
					t.Fatalf("the server does not accept its own answer: %d %s\nanswer: %s", again.Code, again.Body, rec.Body)
				}
			}
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			fzProblem(t, rec)
		default:
			t.Fatalf("status %d for %q: %s", rec.Code, body, rec.Body)
		}
	})
}

type fzItemIn struct {
	ID      int64    `path:"id" minimum:"1"`
	Verbose bool     `query:"verbose"`
	Tags    []string `query:"tag" maxItems:"3"`
	Limit   int      `query:"limit" default:"20" minimum:"1" maximum:"100"`
	Rev     string   `header:"X-Rev" maxLength:"8"`
}

type fzItemBody struct {
	ID    int64    `json:"id"`
	Limit int      `json:"limit"`
	Tags  []string `json:"tags"`
}

type fzItemOut struct{ Body fzItemBody }

type fzPageIn struct{ server.Page }

type fzPageOut struct{ Body server.PageBody[int] }

func fzQueryAPI() *server.API {
	api := server.New("fuzz", "1")
	server.Get(api, "/items/{id}", func(_ context.Context, in *fzItemIn) (*fzItemOut, error) {
		return &fzItemOut{Body: fzItemBody{ID: in.ID, Limit: in.Limit, Tags: fzNonNil(in.Tags)}}, nil
	})
	server.Get(api, "/pages", func(_ context.Context, in *fzPageIn) (*fzPageOut, error) {
		from := 0
		if in.Cursor != "" {
			if err := server.DecodeCursor(in.Cursor, &from); err != nil {
				return nil, server.InvalidCursor(err)
			}
		}
		rows := make([]int, 100)
		for i := range rows {
			rows[i] = from + i
		}
		return &fzPageOut{Body: server.Paginate(rows, in.Limit, func(v int) any { return v + 1 })}, nil
	})
	return api
}

// FuzzRESTQuery fuzzes path segments, raw query strings and headers of parameters, and pagination cursors.
func FuzzRESTQuery(f *testing.F) {
	f.Add(uint8(0), "7", "verbose=true&limit=5&tag=a&tag=b", "r1")
	f.Add(uint8(0), "0", "limit=0", "")
	f.Add(uint8(0), "1.5", "limit=1e2", "")
	f.Add(uint8(0), "", "", "")
	f.Add(uint8(0), ".", "", "")
	f.Add(uint8(0), "7", "tag=a&tag=b&tag=c&tag=d", "")
	f.Add(uint8(0), "9223372036854775808", "limit=%zz", "x")
	f.Add(uint8(1), "", "cursor=MQ", "")
	f.Add(uint8(1), "", "cursor=eyJ", "")
	f.Add(uint8(1), "", "limit=2", "")
	f.Add(uint8(1), "", "cursor=", "")
	api := fzQueryAPI()
	f.Fuzz(func(t *testing.T, mode uint8, seg, raw, rev string) {
		if mode%2 == 0 {
			fzItemCheck(t, api, seg, raw, rev)
		} else {
			fzPageCheck(t, api, raw)
		}
	})
}

func fzItemCheck(t *testing.T, api http.Handler, seg, raw, rev string) {
	t.Helper()
	rec := fzDo(api, http.MethodGet, "/items/"+url.PathEscape(seg)+"?"+raw, nil, "X-Rev", rev)
	if rec == nil {
		return
	}
	fzNoServerError(t, rec)
	switch rec.Code {
	case http.StatusOK:
		var body fzItemBody
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("answer is not JSON: %v %s", err, rec.Body)
		}
		id, err := strconv.ParseInt(seg, 10, 64)
		if err != nil || body.ID != id {
			t.Fatalf("accepted the id %q as %d", seg, body.ID)
		}
		if body.Limit < 1 || body.Limit > 100 || len(body.Tags) > 3 {
			t.Fatalf("a limit or tag count outside its bounds was accepted: %+v", body)
		}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		fzProblem(t, rec)
	case http.StatusNotFound, http.StatusMovedPermanently, http.StatusTemporaryRedirect:
		// The stdlib mux answers before any route runs: an empty segment, a dot segment it cleans, and a segment
		// that is exactly "/" (escaped to %2F, it leaves a "//" path the mux will not route).
		if seg != "" && seg != "." && seg != ".." && seg != "/" {
			t.Fatalf("status %d for id %q", rec.Code, seg)
		}
	default:
		t.Fatalf("status %d for id %q query %q: %s", rec.Code, seg, raw, rec.Body)
	}
}

func fzPageCheck(t *testing.T, api http.Handler, raw string) {
	t.Helper()
	rec := fzDo(api, http.MethodGet, "/pages?"+raw, nil)
	if rec == nil {
		return
	}
	fzNoServerError(t, rec)
	switch rec.Code {
	case http.StatusOK:
		var body server.PageBody[int]
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("answer is not JSON: %v %s", err, rec.Body)
		}
		if body.NextCursor == "" {
			if len(body.Items) != 100 {
				t.Fatalf("the last page has %d items, want all 100 rows", len(body.Items))
			}
			return
		}
		var next int
		if err := server.DecodeCursor(body.NextCursor, &next); err != nil || len(body.Items) == 0 {
			t.Fatalf("next cursor %q does not decode: %v", body.NextCursor, err)
		}
		if next != body.Items[len(body.Items)-1]+1 {
			t.Fatalf("next cursor %d does not follow the last item %d", next, body.Items[len(body.Items)-1])
		}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		fzProblem(t, rec)
	default:
		t.Fatalf("status %d for query %q: %s", rec.Code, raw, rec.Body)
	}
}

type fzFormIn struct {
	Form struct {
		Name  string                `form:"name" required:"true" maxLength:"8"`
		Count int                   `form:"count" minimum:"0"`
		Tags  []string              `form:"tag"`
		File  *multipart.FileHeader `form:"file"`
	}
}

type fzFormBody struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Tags  []string `json:"tags"`
	Size  int64    `json:"size"`
}

type fzFormOut struct{ Body fzFormBody }

// FuzzRESTForm sends arbitrary bodies with arbitrary Content-Types to a form route, urlencoded and multipart.
func FuzzRESTForm(f *testing.F) {
	multi := "--B\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nAda\r\n" +
		"--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\nContent-Type: text/plain\r\n\r\nhello\r\n--B--\r\n"
	f.Add([]byte(multi), "multipart/form-data; boundary=B")
	f.Add([]byte("name=Ada&count=3&tag=x&tag=y"), "application/x-www-form-urlencoded")
	f.Add([]byte("name=Ada&count=-1"), "application/x-www-form-urlencoded")
	f.Add([]byte("%zz=1&name=%ff"), "application/x-www-form-urlencoded")
	f.Add([]byte("{}"), "application/json")
	f.Add([]byte("x"), "multipart/form-data")
	f.Add([]byte(""), "")
	api := server.New("fuzz", "1")
	server.Post(api, "/form", func(_ context.Context, in *fzFormIn) (*fzFormOut, error) {
		b := fzFormBody{Name: in.Form.Name, Count: in.Form.Count, Tags: fzNonNil(in.Form.Tags)}
		if in.Form.File != nil {
			b.Size = in.Form.File.Size
		}
		return &fzFormOut{Body: b}, nil
	})
	f.Fuzz(func(t *testing.T, body []byte, ct string) {
		rec := fzDo(api, http.MethodPost, "/form", body, "Content-Type", ct)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		switch rec.Code {
		case http.StatusOK:
			var b fzFormBody
			if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || b.Count < 0 || b.Size < 0 {
				t.Fatalf("accepted a form with bad values: %v %s", err, rec.Body)
			}
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
			fzProblem(t, rec)
		default:
			t.Fatalf("status %d for Content-Type %q: %s", rec.Code, ct, rec.Body)
		}
	})
}

// fzDocOut is a document that answers with the negotiated format.
type fzDocOut struct{ Body fzUser }

// FuzzRESTNegotiation fuzzes the Accept header (answers) and the request Content-Type (decoding).
func FuzzRESTNegotiation(f *testing.F) {
	f.Add(uint8(0), "application/json", "")
	f.Add(uint8(0), "application/x-protobuf", "")
	f.Add(uint8(0), "*/*;q=0", "")
	f.Add(uint8(0), "text/html, application/*;q=0.1, application/x-protobuf;q=0.9", "")
	f.Add(uint8(0), "application/json;q=abc, application/x-protobuf;q=NaN", "")
	f.Add(uint8(1), "", "application/vnd.api+json")
	f.Add(uint8(1), "", "application/x-protobuf; charset=")
	f.Add(uint8(1), "", "text/plain")
	f.Add(uint8(1), "", "application/json; charset=\"utf-8")
	api := fzRESTAPI()
	server.Get(api, "/doc", func(_ context.Context, _ *struct{}) (*fzDocOut, error) {
		return &fzDocOut{Body: fzNormalize(fzUser{Name: "Ada", Role: "admin", Age: 36})}, nil
	})
	f.Fuzz(func(t *testing.T, mode uint8, accept, contentType string) {
		if mode%2 == 0 {
			rec := fzDo(api, http.MethodGet, "/doc", nil, "Accept", accept)
			if rec == nil {
				return
			}
			fzNoServerError(t, rec)
			switch rec.Code {
			case http.StatusOK:
				ct := rec.Header().Get("Content-Type")
				if ct != "application/json" && ct != "application/x-protobuf" {
					t.Fatalf("Accept %q got Content-Type %q", accept, ct)
				}
				if !strings.Contains(rec.Header().Get("Vary"), "Accept") {
					t.Fatalf("a negotiated answer must vary by Accept")
				}
			case http.StatusNotAcceptable:
				fzProblem(t, rec)
			default:
				t.Fatalf("status %d for Accept %q", rec.Code, accept)
			}
			return
		}
		body := []byte(`{"name":"Ada","role":"member","age":1}`)
		rec := fzDo(api, http.MethodPost, "/users", body, "Content-Type", contentType)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		switch rec.Code {
		case http.StatusOK:
			if contentType == "" {
				return
			}
			mt, _, err := mime.ParseMediaType(contentType)
			if err != nil {
				t.Fatalf("accepted a Content-Type it cannot parse: %q", contentType)
			}
			if mt != "application/json" && mt != "application/x-protobuf" && !strings.HasSuffix(mt, "+json") {
				t.Fatalf("accepted the body as %q", mt)
			}
		case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusUnsupportedMediaType:
			fzProblem(t, rec)
		default:
			t.Fatalf("status %d for Content-Type %q: %s", rec.Code, contentType, rec.Body)
		}
	})
}

type fzErrIn struct {
	Status int    `query:"status" minimum:"400" maximum:"599"`
	Detail string `query:"detail"`
	Field  string `query:"field"`
}

// FuzzRESTErrors returns errors with fuzzed status, detail and field locations. The answer must be the
// requested status and a problem that carries the detail and the location.
func FuzzRESTErrors(f *testing.F) {
	f.Add(400, "bad", "body.name")
	f.Add(500, "", "")
	f.Add(599, "x y", "a[0].b..c")
	f.Add(0, "out of range", "")
	f.Add(404, "\xff\xfe", "[")
	f.Add(422, "x", "a.errors")
	api := server.New("fuzz", "1")
	server.Get(api, "/fail", func(_ context.Context, in *fzErrIn) (*struct{}, error) {
		return nil, server.NewError(in.Status, in.Detail, &server.ErrorDetail{Location: in.Field, Message: in.Detail})
	})
	f.Fuzz(func(t *testing.T, status int, detail, field string) {
		q := url.Values{"status": {strconv.Itoa(status)}, "detail": {detail}, "field": {field}}
		rec := fzDo(api, http.MethodGet, "/fail?"+q.Encode(), nil)
		if rec == nil {
			return
		}
		if !utf8.ValidString(detail) || !utf8.ValidString(field) {
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("invalid UTF-8 in a parameter must be refused by binding, got %d", rec.Code)
			}
			return
		}
		if status < 400 || status > 599 {
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d outside 400-599 must be refused by binding, got %d", status, rec.Code)
			}
			fzProblem(t, rec)
			return
		}
		if rec.Code != status {
			t.Fatalf("asked for %d, got %d: %s", status, rec.Code, rec.Body)
		}
		fzProblem(t, rec)
		var p struct {
			Detail string `json:"detail"`
			Errors []struct {
				Location string `json:"location"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("problem is not JSON: %v", err)
		}
		if utf8.ValidString(detail) && p.Detail != detail {
			t.Fatalf("detail %q came back as %q", detail, p.Detail)
		}
		if utf8.ValidString(field) && field != "" {
			found := false
			for _, e := range p.Errors {
				found = found || e.Location == field
			}
			if !found {
				t.Fatalf("location %q is missing from %s", field, rec.Body)
			}
		}
	})
}

type fzVersion struct {
	Version int `json:"version"`
}

type fzVersionOut struct{ Body fzVersion }

// fzETagListed reports whether If-None-Match lists tag (weak comparison, RFC 9110 13.1.2) or "*".
func fzETagListed(header, tag string) bool {
	strip := func(s string) string { return strings.TrimPrefix(s, "W/") }
	for _, c := range strings.Split(header, ",") {
		c = strings.TrimSpace(c)
		if c == "*" || strip(c) == strip(tag) {
			return true
		}
	}
	return false
}

// FuzzRESTConditional checks If-None-Match against the ETag of the current version: 304 exactly when the
// header lists that tag, and never for the tag of an earlier version.
func FuzzRESTConditional(f *testing.F) {
	for _, s := range []string{"", "*", `W/"x"`, `"a", "b"`, `W/"a"  ,  "b"`, "bogus", ",,,", `"`} {
		f.Add(s)
	}
	version := 0
	api := server.New("fuzz", "1")
	api.ETag = true
	server.Get(api, "/doc", func(_ context.Context, _ *struct{}) (*fzVersionOut, error) {
		return &fzVersionOut{Body: fzVersion{Version: version}}, nil
	})
	f.Fuzz(func(t *testing.T, inm string) {
		version = 1
		oldTag := fzDo(api, http.MethodGet, "/doc", nil).Header().Get("ETag")
		version = 2
		cur := fzDo(api, http.MethodGet, "/doc", nil)
		curTag := cur.Header().Get("ETag")
		if cur.Code != http.StatusOK || oldTag == "" || curTag == "" || oldTag == curTag {
			t.Fatalf("setup: old tag %q, current tag %q, status %d", oldTag, curTag, cur.Code)
		}
		if stale := fzDo(api, http.MethodGet, "/doc", nil, "If-None-Match", oldTag); stale.Code != http.StatusOK {
			t.Fatalf("a tag of an earlier version matched: %d", stale.Code)
		}
		rec := fzDo(api, http.MethodGet, "/doc", nil, "If-None-Match", inm)
		if rec == nil {
			return
		}
		want := fzETagListed(inm, curTag)
		if (rec.Code == http.StatusNotModified) != want || (!want && rec.Code != http.StatusOK) {
			t.Fatalf("If-None-Match %q gave %d, want a match: %v (tag %s)", inm, rec.Code, want, curTag)
		}
	})
}

// fzBearerGood is the independent rule for the scheme below: "Bearer", then the token "good".
func fzBearerGood(auth string) bool {
	return len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") && strings.TrimSpace(auth[7:]) == "good"
}

// FuzzRESTSecurity fuzzes the Authorization header against a bearer scheme.
func FuzzRESTSecurity(f *testing.F) {
	for _, s := range []string{"", "Bearer good", "bearer  good ", "Bearer", "Bearer bad", "Basic good", "Bearer\tgood", "Bearer good, Bearer bad"} {
		f.Add(s)
	}
	const challenge = `Bearer realm="fuzz"`
	api := server.New("fuzz", "1")
	api.AddScheme("key", server.Scheme{
		Spec:      map[string]any{"type": "http", "scheme": "bearer"},
		Challenge: challenge,
		Verify: func(ctx context.Context, r *http.Request, _ []string) (context.Context, error) {
			if tok, ok := server.BearerToken(r); ok && tok == "good" {
				return ctx, nil
			}
			return nil, server.Error401("bad token")
		},
	})
	server.Get(api, "/secret", func(_ context.Context, _ *struct{}) (*struct{ Body string }, error) {
		return &struct{ Body string }{"shh"}, nil
	}, func(o *server.Operation) { o.Security = server.Secured("key") })
	f.Fuzz(func(t *testing.T, auth string) {
		rec := fzDo(api, http.MethodGet, "/secret", nil, "Authorization", auth)
		if rec == nil {
			return
		}
		fzNoServerError(t, rec)
		want := fzBearerGood(auth)
		switch rec.Code {
		case http.StatusOK:
			if !want {
				t.Fatalf("Authorization %q was accepted", auth)
			}
		case http.StatusUnauthorized:
			if want {
				t.Fatalf("Authorization %q was refused", auth)
			}
			fzProblem(t, rec)
			if got := rec.Header().Get("WWW-Authenticate"); got != challenge {
				t.Fatalf("401 without the challenge: %q", got)
			}
		default:
			t.Fatalf("status %d for Authorization %q", rec.Code, auth)
		}
	})
}

type fzRouteIn struct {
	ID string `path:"id"`
}

type fzFileIn struct {
	Path string `path:"path"`
}

// FuzzRESTRouteCapture checks the route label that metrics use: it names a route, or is empty only when
// the mux itself answered (a redirect, a 404 or a 405).
func FuzzRESTRouteCapture(f *testing.F) {
	f.Add(uint8(0), "/items/7")
	f.Add(uint8(0), "/items/")
	f.Add(uint8(0), "/items/a/b")
	f.Add(uint8(0), "/files/a/b/c")
	f.Add(uint8(1), "/items")
	f.Add(uint8(2), "/items/..")
	f.Add(uint8(0), "//items/1")
	api := server.New("fuzz", "1")
	server.Get(api, "/items/{id}", func(_ context.Context, in *fzRouteIn) (*struct{}, error) { return nil, nil })
	server.Get(api, "/files/{path...}", func(_ context.Context, in *fzFileIn) (*struct{}, error) { return nil, nil })
	server.Post(api, "/items", func(_ context.Context, _ *struct{}) (*struct{}, error) { return nil, nil })
	allowed := map[string]bool{"": true, "GET /items/{id}": true, "GET /files/{path...}": true, "POST /items": true}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut}
	f.Fuzz(func(t *testing.T, mode uint8, target string) {
		req, err := http.NewRequest(methods[int(mode)%len(methods)], target, nil)
		if err != nil {
			return
		}
		req.Host = fzHost
		req, label := server.CaptureRoute(req)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		got := label()
		if !allowed[got] {
			t.Fatalf("route label %q is not a route", got)
		}
		if got == "" && !fzMuxAnswer(rec.Code) {
			t.Fatalf("no route matched, yet the answer is %d", rec.Code)
		}
		if got != "" && fzMuxAnswer(rec.Code) {
			t.Fatalf("route %q matched, yet the mux answered %d", got, rec.Code)
		}
	})
}

type fzRawIn struct{ Body []byte }

type fzRawOut struct{ Body []byte }

type fzReaderOut struct{ Body io.Reader }

// FuzzRESTRaw sends arbitrary bytes, under any Content-Type, to a []byte route and an io.Reader route. The
// bytes must come back as they went in, and the size limit must hold.
func FuzzRESTRaw(f *testing.F) {
	f.Add([]byte("hello"), "application/octet-stream")
	f.Add([]byte("\x00\xff"), "text/plain; charset=bad")
	f.Add([]byte{}, "")
	f.Add(bytes.Repeat([]byte("a"), 64), "application/x-protobuf")
	f.Add(bytes.Repeat([]byte("a"), 65), "application/json")
	api := server.New("fuzz", "1")
	limit := func(o *server.Operation) { o.MaxBodyBytes = 64 }
	server.Post(api, "/raw", func(_ context.Context, in *fzRawIn) (*fzRawOut, error) {
		return &fzRawOut{Body: in.Body}, nil
	}, limit)
	server.Post(api, "/copy", func(_ context.Context, in *fzRawIn) (*fzReaderOut, error) {
		return &fzReaderOut{Body: bytes.NewReader(in.Body)}, nil
	}, limit)
	f.Fuzz(func(t *testing.T, body []byte, ct string) {
		for _, target := range []string{"/raw", "/copy"} {
			rec := fzDo(api, http.MethodPost, target, body, "Content-Type", ct)
			if rec == nil {
				return
			}
			fzNoServerError(t, rec)
			switch {
			case len(body) == 0:
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("%s: an empty required body gave %d", target, rec.Code)
				}
				fzProblem(t, rec)
			case len(body) > 64:
				if rec.Code != http.StatusRequestEntityTooLarge {
					t.Fatalf("%s: %d bytes past the 64 limit gave %d", target, len(body), rec.Code)
				}
				fzProblem(t, rec)
			default:
				if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), body) {
					t.Fatalf("%s: %d bytes came back as %d bytes with status %d", target, len(body), rec.Body.Len(), rec.Code)
				}
			}
		}
	})
}
