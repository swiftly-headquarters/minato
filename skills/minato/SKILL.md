---
name: minato
description: Write and change HTTP and gRPC endpoints with minato, a Go app server framework where each route is a typed function and its input and output structs define binding, validation and the OpenAPI 3.1 document. Covers path, query, header and cookie params, JSON bodies, custom validation hooks, PATCH with optional and nullable fields, other request body formats, several response types per route, form and file uploads, streaming and server-sent events, response formats, protobuf request and response bodies, gRPC (unary, client, server and bidirectional streams, reflection) with a generated .proto and clients, validation errors nested by field, groups, middleware (logging, CORS, gzip, timeouts), security, serving static files, a single-page app or a reverse proxy to a dev server, writing the OpenAPI spec to a file or checking it in CI, generating SDKs from it with takumi, running over TLS or a unix socket with start and stop hooks, in-process API tests, request IDs, bearer auth, rate limiting, health checks, Prometheus metrics, ETags. Use when a Go project imports github.com/swiftly-headquarters/minato/server, middleware, web or servertest, or when asked to add or edit an endpoint, request or response type, validation rule, upload, stream, error response, gRPC method, protobuf message or API spec in such a project.
---

# minato

Go app server framework, standard library only. A handler is a plain function; its input and output struct types drive request binding, validation and the OpenAPI spec. Routes are registered in code: no code generation, no file-based routing.

Install: `go get github.com/swiftly-headquarters/minato/server`. Needs Go 1.24+.

## Skeleton

```go
api := server.New("My API", "1.0.0")
api.Spec.Servers = []server.Server{{URL: "https://api.example.com"}}

server.Get(api, "/users/{id}", getUser)
server.Post(api, "/users", createUser, func(o *server.Operation) {
	o.Summary = "Create a user"
	o.Tags = []string{"users"}
	o.DefaultStatus = http.StatusCreated
})

ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()
err := api.Run(ctx, ":8080") // serves /openapi.json and /docs too; on ctx done it drains in-flight requests (api.ShutdownTimeout, default 10s) and returns nil
```

`*API` is also a plain `http.Handler` if you want your own `http.Server` or `httptest`.

- Helpers: `server.Get/Post/Put/Patch/Delete/Head/Options(r, path, handler, opts ...func(*Operation))`, where `r` is the `*API` or a `*Group`. (A GET route already answers HEAD.) Anything else (custom `OperationID`, `MaxBodyBytes`, `Deprecated`): `server.Register(r, server.Operation{Method: ..., Path: ...}, handler)`.
- Handler signature is always `func(ctx context.Context, in *In) (*Out, error)`. `In` and `Out` must be structs; use `*struct{}` and return `nil, nil` for no output (204).
- Paths use `net/http` patterns: `{id}`, catch-all `{path...}`, exact root `/`.
- Operation ID defaults to e.g. `get-users-by-id`.
- Registration **panics** on bad types, bad tags, or a path param missing from the path. That is intended; run the server (or a test that builds the API) after changing types.

## Input struct

| Field | Source |
|-------|--------|
| tag `path:"id"`, `query:"q"`, `header:"X-Token"`, `cookie:"sid"` | request parameter. Scalar or slice of scalar only. Path params are always required. |
| field named `Body` | JSON body, validated against its type. `[]byte` = raw bytes, no JSON. Required unless a pointer or `required:"false"`. |
| field named `Form` | form body, see Forms and uploads. Can't be combined with `Body`. |
| embedded structs | promoted, so shared params can live in one embedded type |

Slices in query/header accept repeated keys and commas (`?tag=a&tag=b,c`).

```go
type CreateInput struct {
	Org   string `path:"org"`
	Dry   bool   `query:"dry" default:"false"`
	Token string `header:"X-Token" required:"true"`
	Body  struct {
		Name string `json:"name" minLength:"1" maxLength:"64" doc:"Display name"`
		Role string `json:"role" enum:"admin,member" default:"member"`
	}
}
```

## Output struct

```go
type CreateOutput struct {
	Status   int    // optional: non-zero overrides the default status
	Location string `header:"Location"`
	Body     User   // omit for 204; []byte = raw body (set Content-Type via a header field)
}
```

Default status is 200 (204 with no `Body`); override per route with `o.DefaultStatus`. The body is encoded by `Accept` negotiation (JSON by default, see Formats); a `[]byte`, `io.Reader` or `server.SSE` body is sent as is. A `header:"Content-Type"` field on the output overrides the type for encoded and raw bodies.

## Forms and uploads

```go
type UploadInput struct {
	Form struct {
		Title string                `form:"title" minLength:"1"`
		Tags  []string              `form:"tag"`
		File  *multipart.FileHeader `form:"file" required:"true"` // []*multipart.FileHeader for several
	}
}
```

- Fields tagged `form:"name"` bind and validate like query params (same tags; a 422 reports location `form.title`).
- Without file fields the route accepts urlencoded and multipart; with one, multipart only. Any other content type returns 415.
- The whole body is capped by `MaxBodyBytes` (default 1 MiB): raise `o.MaxBodyBytes` on upload routes. Parts over 8 MiB spill to temp files that are removed after the handler returns, so open the file inside the handler.

## Streaming

- `Body io.Reader` (or `io.ReadCloser`, closed afterwards) is copied to the client and flushed as it goes. Set the type with a `header:"Content-Type"` field; the default is `application/octet-stream`.
- `Body server.SSE` sends server-sent events: `func(ctx context.Context, send func(server.SSEEvent) error) error`. Call `send(server.SSEEvent{Event: "tick", Data: v})` (Data is JSON-encoded unless it is a string or `[]byte`). Return when `ctx` is done or `send` fails; the response ends when the function returns. The 200 is sent before the function runs, so any error it returns can only be logged, not sent to the client.
- Neither is negotiated or validated. `middleware.Gzip` flushes correctly with both.

## Formats

`api.Formats` maps lower-case media types to `func(any) ([]byte, error)`, JSON by default. Add to it before registering routes so the spec lists them: `api.Formats["application/xml"] = xml.Marshal` (use `xml:` tags on the body types). The `Accept` header picks the best match by q-value (JSON wins ties); no match returns 406 before the handler runs. Errors are always `application/problem+json`.

Request bodies: JSON is built in, and a missing `Content-Type` is read as JSON, and a type that is neither JSON, `+json` (such as `application/merge-patch+json`) nor registered in `Decoders` is a 415. `api.Decoders["application/yaml"] = func(b []byte) (any, error)` adds a type, chosen by `Content-Type`; set it before registering routes so the spec lists it. The decoder must return a generic value (string-keyed maps, slices, strings, numbers, bools), because the result is validated and bound like JSON. Formats that can't (XML) belong in a handler with a `[]byte` body.

## Protobuf and gRPC

No dependency, no codegen on the server: messages come from the same structs and tags as the spec. Verified with `protoc` 3.21, `grpcurl` 1.9 and grpc-go 1.72.

**To expose an API over gRPC**

1. `api.GRPCService = "acme.users.v1.Users"` before registering routes (default `minato.API`). It is part of every call, so pick a versioned name and keep it.
2. Run it normally. `Run`/`Serve` accept HTTP/1.1 and cleartext HTTP/2 (h2c) on one port; with `api.TLS` HTTP/2 is negotiated. `api.DisableGRPC = true` turns gRPC and h2c off.
3. `curl -s localhost:8080/api.proto -o api.proto` (or `api.ProtoFile()`). It is generated from the routes. The server also answers gRPC reflection (v1, v1alpha) from the same description. Reflection goes through `api.Use` middleware like any call (auth and rate limits apply) but not through group middleware or `Security`, so `grpcurl` works without the file once the middleware allows it.
4. Before publishing, pin field numbers (below), then commit `api.proto` and fail CI when it changes.
5. Call it: `grpcurl -plaintext -proto api.proto -H 'authorization: Bearer T' -d '{"name":"Ada"}' localhost:8080 acme.users.v1.Users/GetHello` (drop `-plaintext` for TLS), or generate a client.

**Go client** (`go install google.golang.org/protobuf/cmd/protoc-gen-go@latest google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest`; the file has no `go_package`, so map it):

```bash
protoc --go_out=. --go_opt=Mapi.proto=example.com/app/pb --go_opt=module=example.com/app \
       --go-grpc_out=. --go-grpc_opt=Mapi.proto=example.com/app/pb --go-grpc_opt=module=example.com/app api.proto
```

```go
conn, _ := grpc.NewClient("localhost:8080", grpc.WithTransportCredentials(insecure.NewCredentials()))
client := pb.NewUsersClient(conn)
ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer T") // metadata = request headers
res, err := client.GetUsersById(ctx, &pb.GetUsersByIdRequest{Id: proto.Int64(5)}) // optional fields are pointers
status.Code(err), status.Convert(err).Message()
```

**Routes become methods.** `/users/{id}` with `OperationID` `get-users-by-id` (the default) is `GetUsersById`. Request message: one field per `path`/`query`/`header`/`cookie` param (named as the param, invalid characters become `_`, so `X-Trace` is `X_Trace`, with a `json_name`) plus `body`. Response message: one field per `header` output field plus `body`. Two routes with the same method name panic at registration; set `o.OperationID`. Multipart forms, `io.Reader` bodies and SSE are not exposed; `[]byte` bodies are `bytes`. Identifiers are ASCII only: other letters in an `OperationID` act as word breaks.

**A call is an ordinary request** through middleware, `Security` schemes, validation and the handler. Metadata becomes headers (`authorization`, `idempotency-key`, `x-request-id`; `-bin` keys stay base64; `content-type`, `te`, `accept`, `accept-encoding` and `grpc-*` are not forwarded), and headers the handler or middleware set come back as metadata (not `content-*`/`grpc-*`). `grpc-timeout` is the context deadline (overflowing values are ignored). Request gzip is accepted; responses of 1 KiB or more are gzipped when `grpc-accept-encoding` allows. One message per unary call, limited to `MaxBodyBytes` before and after decompression.

**Status codes:** 400/406/415/422 InvalidArgument, 401 Unauthenticated, 403 PermissionDenied, 404 NotFound, 409 Aborted, 412 and other 4xx FailedPrecondition, 413/429 ResourceExhausted, 408/504/expired deadline DeadlineExceeded, client cancel Cancelled, 501 Unimplemented, 502/503 Unavailable, other 5xx Internal. `grpc-message` is the problem `detail` followed by the validation problems (`body.email: expected format email`); validation problems also go in `grpc-status-details-bin` as a `google.rpc.BadRequest` (read with `status.Convert(err).Details()`). Unknown service or method is Unimplemented.

**Streams:** a route whose output `Body` is `server.SSE` is a server-streaming method of `{id, event, data}` messages; an `io.Reader` body streams `{body}` chunks. Form routes are methods too (a file is `bytes`, named after its field). Client, server and bidirectional streams with typed messages are gRPC-only (no REST route, not in OpenAPI): `server.GRPCClientStream(api, server.Operation{OperationID: "Sum"}, func(ctx, recv func() (*In, error)) (*Out, error))`, `server.GRPCServerStream(..., func(ctx, in *In, send func(*Out) error) error)`, `server.GRPCBidiStream(..., func(ctx, recv, send) error)`. `recv` returns `io.EOF` when the client is done; each message is validated (`message.n: ...`) and its error ends the call with InvalidArgument if returned. `Security`, `MaxBodyBytes` (per message) and middleware apply once per call; `ReadTimeout` does not cut a client stream, `middleware.Timeout` does.

**Codecs:** `application/grpc` and `application/grpc+proto` are protobuf. `application/grpc+json` is JSON with the REST names; it also accepts `protojson` style (64-bit integers as strings, omitted zeros). From grpc-go register a codec named `json` and use `grpc.CallContentSubtype("json")`. gRPC-web (`application/grpc-web`, `+proto`, `+json`) and `grpc-web-text` (base64 both ways) work over HTTP/1.1 and HTTP/2 on the same port, so browsers can use takumi's TypeScript gRPC SDK (unary and server streams; browsers cannot send streams). Its per-call options are `timeout` (ms, sent as `grpc-timeout`), `onHeaders` and `onTrailers`; `GrpcError` has `code` and `violations` (the `BadRequest` field problems), and an abort is code 1, a timeout code 4. takumi's Go client uses wrapper structs for optional fields and oneofs (`&sdk.GetUserRequest_ID{ID: 5}`), not the pointers `protoc-gen-go` makes.

**Protobuf over REST:** `Content-Type: application/x-protobuf` (also `application/protobuf`, `application/vnd.google.protobuf`) and `Accept: application/x-protobuf`; only the `Body` is protobuf, params stay HTTP. The message is the type of the `body` field in `api.proto`: `curl -s -H 'Accept: application/x-protobuf' host/hello | protoc --decode=pkg.GetHelloResponseBody api.proto`, and `protoc --encode=pkg.UserInput api.proto < in.txt` for requests. Errors stay problem+json. Ties in `Accept` go to JSON, then your own formats, then protobuf. Turn off with `delete(api.Formats, "application/x-protobuf")` and the same on `api.Decoders`.

**Field numbers** follow struct field order from 1, names are the `json` tag names. Reordering renumbers, so before publishing pin them with a `proto:"1"` tag on the field (for example `json:"name" proto:"1"`); the same tag on `path`/`query`/`header` input fields and on `Body` pins the numbers in the gRPC request and response messages. Valid: 1 to 536870911 except 19000-19999; duplicates panic. Untagged fields take the lowest free number. Never change or reuse the number of a published field.

**Types:** string, bool, int32/int64 (`int` is 64-bit), uint32/uint64, float/double, `[]byte` as bytes, struct as message, slices as `repeated` (packed numbers), `map[string]T`, `time.Time` and other string types as string; `any`, `json.RawMessage` and custom schemas as `bytes` holding JSON text. Pointer, `Optional`, `Nullable`, `default` or `omitempty` make a scalar `optional` (presence kept); a missing required scalar is zero and the tags still check it; a missing required message fails; `null` is "not sent". A non-object body is wrapped as `{value = 1}`. Unknown fields are skipped, a wrong wire type is a 400, repeated singular messages merge, bytes equal the official canonical encoding. Lists of lists and maps of lists or maps wrap each inner list or map in a message `{value = 1}` (named `<Message><Field>Item`); JSON is unchanged.

**Testing:** `servertest` is REST only. For gRPC, `go api.Serve(ctx, ln)` on `127.0.0.1:0` and `grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))`.

**Behind a proxy:** gRPC needs HTTP/2 end to end (nginx `grpc_pass`, Envoy HTTP/2 upstream); not run here. Give `RateLimit` a `Key` function, since the connection address is the proxy.

| You see | Fix |
| --- | --- |
| `Unimplemented: unknown method` | service is `api.GRPCService`, method is the CamelCase `OperationID`; compare with `/api.proto` |
| `InvalidArgument: invalid request message` | client built from another `api.proto`: regenerate, pin numbers |
| `Unauthenticated` but REST works | send the credential as metadata (`authorization`), not in the message |
| cannot connect, HTTP/1.1 only | `api.DisableGRPC` is true, or a proxy downgrades to HTTP/1.1 |
| REST protobuf gives 406/415 | the body type is not representable, or protobuf was removed from `Formats`/`Decoders` |

Not supported: the gRPC health service.

## Several response types

`o.Responses = []server.Response{{Status: 202, Description: "...", Body: Accepted{}}}` documents extra statuses and bodies in the spec (any status 100-599, else registration panics; a `Body` is a zero value of the type, nil for none). The output struct then returns whichever it wants: `Status int` plus `Body any`. Documentation only, the runtime doesn't check the body against the list. An entry for the default status replaces its description and body, and keeps the header fields.

## Custom schemas

A type whose JSON form differs from its Go shape implements `server.Schemer` (`Schema() *server.Schema`, called on a zero value) so the spec describes it correctly. Without a hook, `encoding.TextMarshaler` types are documented as `string`, `json.Marshaler` types as "anything", and `*multipart.FileHeader` as binary. Field tags (`doc`, `example`, ...) still apply on top.

## Validation tags

`doc format enum default example minimum maximum exclusiveMinimum exclusiveMaximum multipleOf minLength maxLength minItems maxItems uniqueItems pattern required`

- `multipleOf` must be above 0 (else registration panics). `uniqueItems:"true"` compares numbers by value (`1` equals `1.0`) and reports the later duplicate's index.

- `enum:"a,b"` is a comma list. On a slice, `enum`, `minimum`/`maximum`, `minLength`/`maxLength`, `pattern` and `format` constrain each item, while `minItems`/`maxItems`/`uniqueItems` constrain the slice. A `null` item is a 422 unless the element type is `server.Nullable`. A JSON key that differs from a field name only in case is a 422.
- Body object fields are required unless they are pointers, `omitempty`/`omitzero`, have a `default`, or set `required:"false"`. `required:"true"` forces it.
- Defaults are filled in before the handler runs.
- `format` is documented in OpenAPI and, for strings, enforced for `email` (a bare address, no display name), `uuid`, `date-time` (RFC 3339), `date`, `uri` (needs a scheme), `ipv4`, `ipv6` and `byte` (base64; automatic for `[]byte`). Any other format is documentation only: add `pattern` to enforce it.
- Invalid input returns 422 with the problems listed (at most 100; an array over `maxItems` is not echoed back); bad JSON, or anything after the JSON value, returns 400; a number with spaces around it in a query, header or cookie is a 422; oversized body returns 413 (`api.MaxBodyBytes`, default 1 MiB).
- Statuses minato sends on its own: 406 (no registered format matches `Accept`, checked before the handler runs), 415 (form route, other content type), 503 (`middleware.Timeout` fired), 413, 422, 400.

## Custom validation

A cross-field check is a `Validate(ctx context.Context) []error` method on the input struct, or on the `Body` type (both run, input first). It runs only after binding and tag validation passed, so it sees defaults and parsed values, and its errors are added to the same 422. `server.FieldError("body.end", "must be after start")` sets the location; a plain `error` gets none and its text is sent to the client, so never return internal errors. Nested types deeper than `Body` are not checked.

## PATCH: Optional and Nullable

For partial updates use `server.Optional[T]` (omitted vs sent, including the zero value) and `server.Nullable[T]` (also an explicit `null`). Both have `Value T` and `Set bool`, `Nullable` also `Null bool`:

```go
type PatchBody struct {
	Name server.Optional[string] `json:"name" minLength:"1"`
	Nick server.Nullable[string] `json:"nick"`
}
if b.Name.Set { u.Name = b.Name.Value }
if b.Nick.Set { if b.Nick.Null { u.Nick = "" } else { u.Nick = b.Nick.Value } }
```

They are never required, tags apply to `T`, and `null` for an `Optional` is a 422 ("omit the field, or use server.Nullable"). The spec shows `Nullable` as `type: ["string","null"]` (or `anyOf` with null for objects and refs). Use `omitzero` when marshalling them in outputs. `Optional` also works on query and header params. Don't use pointers for this: a `*T` can't tell omitted from null.

## Errors

Return `server.Error400/401/403/404/409/422(detail)` or `server.NewError(status, detail, details...)`. They produce an RFC 9457 `application/problem+json` response. Any other error becomes an opaque 500 (logged via `slog`, message not sent to the client), so wrap expected failures in these helpers. A panic in a handler or middleware is recovered the same way (logged with a stack, 500 to the client).

A 422 lists every problem at once (max 100) twice: `errors` is a flat list of `{location, message, value}` and `fields` nests the messages by input shape like Discord does (`fields.body.items["1"].qty._errors[0].message`; array indexes are keys, request-level problems are under a top-level `_errors`). `NewError(status, detail, details...)` fills `fields` from the details' `Location` strings (`body.a.b[0]`). `Validate` hooks run only after the tag checks pass.

The spec documents a generic `default` error response. To list specific statuses per route, set `o.Errors = []int{404, 409}` (4xx/5xx only, otherwise registration panics). A 422 is added to the spec automatically for any route with params, a body or a `Validate` hook, so don't list 422 yourself. In middleware, reject with `server.WriteError(w, server.Error401("..."))` so the response matches the rest of the API.

## Groups and middleware

```go
// server.Middleware is plain net/http middleware: func(http.Handler) http.Handler

api.Use(logging)                                  // whole API, docs and 404s included; first added = outermost; call before serving
v1 := api.Group("/v1", rateLimit)                 // prefix + middleware
v1.Tags = []string{"v1"}                          // inherited by routes registered after this line
admin := v1.Group("/admin", requireToken)         // sub-group: parent prefix, middleware, tags, security carry over
server.Get(admin, "/stats", stats)                // GET /v1/admin/stats
```

- Group middleware runs before the request is bound, so a rejected request never reaches validation or the handler. Parent middleware runs before child.
- `Group.Use`, `Group.Tags` and `Group.Security` only affect routes registered afterwards.
- `server.Get(g, "/", h)` inside group `/v1` matches exactly `/v1/`.

## Middleware package

`github.com/swiftly-headquarters/minato/middleware`, all plain `func(http.Handler) http.Handler`:

- `Logger(*slog.Logger)`: one line per request (method, path without query, status, bytes, duration); nil uses `slog.Default()`.
- `CORS(CORSConfig{AllowOrigins, AllowMethods, AllowHeaders, ExposeHeaders, AllowCredentials, MaxAge})`: install with `api.Use`, never on a group, because preflights match no route. `AllowCredentials` with `"*"` panics.
- `Gzip()`: compresses everything for gzip clients (no size or type filter) and passes 204, HEAD and already-encoded responses through.
- `Timeout(d)`: sets a context deadline only, so handlers must pass `ctx` to slow calls. A returned error wrapping `context.DeadlineExceeded` becomes a 503 problem. Keep it off SSE and long streams.

Typical order (first = outermost): `api.Use(middleware.RequestID(ids), middleware.Logger(nil), metrics.Middleware(), middleware.CORS(cfg), middleware.RateLimit(limits), middleware.Gzip())`.

### Production middleware

- **`RequestID(RequestIDConfig{Header, Generate, IgnoreIncoming})`**: every request gets an ID, set as `X-Request-ID` (or `Header`) on the response and on the request headers (so `web.Proxy` forwards it), and stored in the context: `middleware.RequestIDFromContext(ctx)`. Default is 32 random hex chars (`middleware.NewRequestID()`). A custom generator is `Generate: func(r *http.Request) string { return "api-" + middleware.NewRequestID() }`; an empty return falls back to the default. A valid incoming ID (1-128 printable ASCII, no spaces) is kept unless `IgnoreIncoming`; anything else is replaced. Put it first so `Logger` and everything after sees the ID. `Logger` adds `request_id` itself, and minato's unhandled-error and panic logs include it.
- **`SlogContext(handler)`**: wraps a slog handler so records logged with a request context (`slog.InfoContext(ctx, ...)`) get `request_id`. `slog.SetDefault(slog.New(middleware.SlogContext(slog.NewJSONHandler(os.Stdout, nil))))`. Never wrap `slog.Default().Handler()` (deadlock).
- **`Bearer(verify func(ctx, token) (context.Context, error))`**: enforces `Authorization: Bearer`. No or malformed header: 401 with `WWW-Authenticate: Bearer`. Ordinary error from `verify`: 401 `invalid_token` without details. Return a `*server.ErrorModel` (`server.Error403(...)`, `server.NewError(503, ...)`) to choose the response. Return a derived context to pass the user to handlers. Use on a group; pair it with `Security = server.Secured("bearer")` so the spec says the same. Compare secrets with `crypto/subtle`. `Bearer(nil)` panics.
- **`RateLimit(RateLimitConfig{Rate, Burst, Key, MaxKeys, Now})`**: in-memory token bucket per client, 429 problem with `Retry-After`. `Rate` (per second, above 0, else panic) and `Burst` (default `ceil(Rate)`). Default key is the connecting address with IPv6 grouped by /64; behind a proxy supply `Key` (the real client address), and return `""` to exempt a request. Per process, bounded by `MaxKeys` (10000): fully refilled clients are dropped first, and clients past the limit share one overflow bucket, so churning addresses can't reset a limited client. An address with no host shares the key `unknown`. `Rate` must be finite. Place it after `CORS`.
- **`NewMetrics()`**: `m.Middleware()` records, `server.Handle(api, "GET /metrics", m)` serves Prometheus text: `http_requests_total{method,route,status}`, `http_request_duration_seconds`, `http_requests_in_flight`. `route` is the registered pattern; requests that reached no route (404, 405, or rejected by middleware that runs earlier, like `RateLimit`) are `unrouted`; unusual methods are `OTHER`. Protect `/metrics` if the server is public.
- **Health** (package `web`): `server.Handle(api, "GET /healthz", web.Live())` and `server.Handle(api, "GET /readyz", web.Ready(timeout, map[string]web.Check{"db": func(ctx) error {...}}))`. Checks run concurrently; 503 if any fails, panics or times out; the body only says `ok`/`failed`/`timeout` per check (errors are logged, not sent).
- **ETag**: `api.ETag = true` gives negotiated 200 GET/HEAD responses a weak `ETag` and answers `If-None-Match` with an empty 304 (the handler still runs). A handler-provided `header:"ETag"` output field is used instead and honoured even when `api.ETag` is off. Streams, raw bodies, errors and other statuses are untouched.

## Static files, SPAs and proxies

`github.com/swiftly-headquarters/minato/web` returns plain `http.Handler`s; mount them with `server.Handle(r, pattern, h)` (`r` is the `*API` or a `*Group`; the group prefix and middleware apply; not in the spec).

```go
build, _ := fs.Sub(dist, "dist")                                   // dist is an embed.FS of the front-end build
server.Handle(api, "/", web.Static(build, web.Config{SPA: true, Immutable: "/assets/"}))

h, err := web.Proxy("http://localhost:5173")                       // dev: forward to Vite/Next; err if not http(s)://host
server.Handle(api, "/", h)
```

- `"/"` is the catch-all: typed routes, `/openapi.json` and `/docs` win because the mux prefers the most specific pattern. Put the API under routes that are real patterns, not under the catch-all. Registering two handlers for the same pattern panics.
- `Static`: no directory listings, dotfiles are 404 (except `.well-known`, and Windows 8.3 names like `ENV~1` are 404 too), `index.html` is always `Cache-Control: no-cache`, Range works, only GET/HEAD (405 otherwise). `Immutable` is a prefix inside the FS (`"/assets/"`) for content-hashed files only; it matches whole path segments. Every file is sent with `X-Content-Type-Options: nosniff`. To serve a folder from disk use `web.Dir("./dist")` (rooted, does not follow links out of the folder), never `os.DirFS`, which follows symlinks and Windows junctions.
- `SPA: true` falls back to `index.html` only for GET/HEAD requests with `Accept: text/html` and no file extension. A `fetch` to an unknown `/api/x` or a missing `/x.js` is still a 404, so don't expect curl without an Accept header to see the fallback.
- A subtree mount needs `http.StripPrefix`: `server.Handle(api, "/static/", http.StripPrefix("/static", web.Static(fsys, web.Config{})))`. The handler otherwise sees the full path, group prefix included.
- `Proxy` replaces client `X-Forwarded-*`/`Forwarded` headers, proxies WebSocket upgrades (HMR), prepends the target's path, and returns a 502 problem if the upstream is down or sends no headers within 30 s; a request target that isn't a plain path gets a 400. Keep `middleware.Timeout` off routes that proxy WebSockets or streams.
- Switching embedded build vs dev proxy on an env var (see `example/rest/web.go`) is the usual pattern. `go:embed` needs the build directory to exist when compiling.

## Security

```go
api.AddScheme("bearer", server.Scheme{
	Spec:      map[string]any{"type": "http", "scheme": "bearer"},
	Challenge: "Bearer",
	Verify: func(ctx context.Context, r *http.Request, scopes []string) (context.Context, error) {
		token, ok := server.BearerToken(r)
		if !ok { return nil, errors.New("missing token") }
		// return a context for the handler, or an error
		return ctx, nil
	},
})
admin.Security = server.Secured("bearer")      // or o.Security = server.Secured("bearer", "admin") for scopes on one operation; an operation's own value replaces the group's
```

- Registered with `AddScheme`, the scheme is enforced on every route that names it, after group middleware and before binding. A plain error from `Verify` is a generic 401 with `Challenge` as `WWW-Authenticate`; a `*server.ErrorModel` (for example `server.Error403`) is sent as is.
- Alternatives are OR-ed (`[]map[string][]string{{"bearer": nil}, {"key": nil}}`); schemes in one alternative are AND-ed.
- `AddScheme` needs a `Verify` (panics otherwise). An OR list that mixes an enforced alternative with a documentation-only or empty one panics at registration, since it would open the route. `server.Handle` on a group enforces the group's `Security`. `api.Spec.Security` applies to routes and mounts that set none of their own (set it before registering routes); `o.Security = []map[string][]string{}` opts out.
- Registered only with `BearerAuth`, a scheme is documentation and not enforced. An unregistered name panics at registration, so register schemes before the routes that use them.
- Secured routes document a 401.

## Security headers, idempotency, pagination, readiness, tracing

- `api.Use(middleware.SecureHeaders(middleware.SecureHeadersConfig{}))`: nosniff, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`. `ContentSecurityPolicy` and `HSTSMaxAge` are opt-in (a CSP like `default-src 'none'` breaks pages that load scripts, such as `/docs` or a SPA).
- `api.Use(middleware.Idempotency(middleware.IdempotencyConfig{}))`: POST/PATCH with `Idempotency-Key` replay the first final response (marked `Idempotent-Replayed: true`); keys are scoped per caller (hash of `Authorization`, `Cookie` and `Host`, override with `IdempotencyConfig.Scope`), so another user never gets your replay or blocks your key; same caller and key with a different method, path, body or `Accept-Encoding` is 422; a replay never copies `Set-Cookie`, `Vary`, `X-Request-Id`, `Access-Control-*` or headers set by outer middleware; a duplicate while the first runs is 409. 5xx and 401/403/408/425/429 are not stored so they can be retried. `TTL` (24 h) is how long a response is kept, `LockTTL` (5 min) how long an unfinished request holds its key; keep it above your longest request, since a longer handler can be started again. The default store is in-memory (at most 10000 keys and 32 MiB of responses; it evicts finished entries only, and answers 503 when full of unfinished ones); for several instances implement `middleware.IdempotencyStore`:
  - `Begin(ctx, key, fingerprint, ttl) (existing *IdempotencyEntry, claim string, err error)` is one atomic step (Redis `SET NX PX`, unique insert): a free key stores a pending entry for `ttl` and returns `nil`, a non-empty `claim` token and no error; a taken key returns a copy and an empty claim. Exactly one of N concurrent callers gets a claim. An error here makes the middleware answer 503 without running the handler.
  - `Finish(ctx, key, claim, entry, ttl)` replaces the pending entry with the final one for `ttl` (the response TTL). `Release(ctx, key, claim)` deletes it and is not an error for an unknown key. Both do nothing unless `claim` still owns the key, so an expired owner can't overwrite a newer result. Their errors are only logged, and their context is not cancelled when the client hangs up.
  - Return copies, never "key exists" as an error, and let pending entries expire by themselves. Test with `idempotencytest.Run(t, func(t *testing.T) middleware.IdempotencyStore { return newStore(t) })`, each call returning an empty store.
- Pagination: embed `server.Page` in the input (`limit`, default 20, max 100; `cursor`), return `server.PageBody[T]`, and build it with `server.Paginate(rows, in.Limit, func(x T) any { return x.ID })` after fetching `in.Limit+1` rows. Decode incoming cursors with `server.DecodeCursor`, and on failure return `server.InvalidCursor(err)` (a 422 on `query.cursor`). Cursors are opaque; the next cursor is absent on the last page.
- `api.ShutdownDelay = 5 * time.Second` keeps serving after shutdown starts so a load balancer can drain. `server.Handle(api, "GET /readyz", web.ReadyFor(api, timeout, checks))` answers 503 `draining` from the moment shutdown starts. HTTP timeouts default to header 10 s, read 1 min, idle 2 min, write none (streams); raise `ReadTimeout` for big uploads.
- `api.Use(middleware.Trace(tracer))`, where `Tracer` is `Start(r *http.Request) (context.Context, middleware.Span)` and `Span` is `End(middleware.SpanResult)`. The returned context reaches the handler; `End` runs once with `Route` (the matched pattern such as `GET /users/{id}`, or `unrouted`) and `Status` (500 after a panic). Name the span in `End`, since the route is unknown in `Start`. A nil span skips the request, a nil context keeps the request's own, `Trace(nil)` panics. `middleware.TracerFunc` adapts a function. Wrap OpenTelemetry or anything else in the app; the framework has no dependency.

## OpenAPI

Served at `/openapi.json`, docs UI at `/docs`: a built-in interactive reference built from kumiko components (a sidebar with filters, one operation at a time with a resizable console to try it, see samples in curl/JS/Python/Go/HTTP, and a request history; models, search, light and dark). It also documents the gRPC methods (kinds, messages, calls over gRPC-web from the browser, grpcurl and grpc-go samples) and the MCP tools (connect snippets, arguments and results, a console that calls `tools/call`); their data is `GET /docs.json` with no external requests and the spec inlined per request. It uses inline scripts and styles, so a CSP for `/docs` needs `'unsafe-inline'`; `api.Docs = api.OfflineDocs()` serves a server-rendered page with no JavaScript instead, and `api.Docs` takes any `http.Handler`. The page's source is `docs-ui` in the minato repo; its build in `server/docsui` is committed. Also served as YAML at `/openapi.yaml`. Don't register your own routes on those paths. `api.Spec` is a plain struct tree you can edit before serving: `Servers`, `Info`, `Security`, `Components.SecuritySchemes`.

Without starting a server: `api.WriteSpec("openapi.yaml")` (`.yaml`/`.yml` give YAML, anything else JSON), or `api.SpecJSON()` / `api.SpecYAML()` for bytes. Typical use is a small `openapi` subcommand in the app's `main` that builds the API and calls `WriteSpec`, with the file committed and CI failing when regenerating it changes anything (`git status --porcelain -- openapi.json` non-empty). Spec files can be fed to `takumi` (`takumi -input openapi.json -output ./sdk -lang go|typescript`) to generate a typed client; in CI, pin its version.

What the takumi clients do with minato features (needs a takumi newer than v0.1.1): `server.SSE` routes (`text/event-stream`) are an `AsyncIterable<SSEEvent>` in TypeScript and a `*SSEStream` (`Recv`, `Close`) in Go. Output `header` fields are returned by a `<method>WithResponse` sibling of the plain method, which keeps returning only the body; it also exists for routes with several 2xx body types (the union, `any` in Go), and the plain method returns the first 2xx body. Declare the default status in `o.Responses` too, because a `Body any` is an empty schema (`unknown`/`any`). Slices in a `Form` are sent as repeated fields, a slice of files as one part per file. TypeScript `ApiError.response` and Go `APIError.Header` expose error headers.

## Running

`api.Run(ctx, addr)` serves until `ctx` is done. Without `api.TLS` it also accepts cleartext HTTP/2 (h2c) on the same port, which gRPC clients use (`api.DisableGRPC = true` turns that off). `addr` is `":8080"`, or `"unix:/run/app.sock"` for a unix socket (a stale socket file from a crash is replaced; a live socket or a regular file at that path is an error). `api.Serve(ctx, ln)` takes your own listener (port 0 in tests, systemd sockets). Set `api.TLS = &tls.Config{Certificates: ...}` (or `GetCertificate`) before running to serve HTTPS with HTTP/2; a config with no certificate makes it return an error. `api.OnStart = func(net.Addr)` runs after the listener is bound and before requests are served; `api.OnStop = func(context.Context)` runs after in-flight requests finished or `ShutdownTimeout` passed (the context has its own `ShutdownTimeout` deadline), and also if the server fails after starting, but not if binding failed. Use `OnStop` to close databases.

## Not supported (don't invent it)

Security schemes beyond a `Verify` hook (OAuth flows, scope checks beyond what `Verify` does, token issuance), request bodies that can't decode to a generic value (XML) besides JSON, forms and `Decoders`, validation hooks on types nested below `Body`, a hard request timeout (`Timeout` is cooperative), transports other than HTTP and unary gRPC.

## Testing

Use `github.com/swiftly-headquarters/minato/servertest`, which calls the API in process (no ports):

```go
c := servertest.New(t, api)                        // build api in a helper so tests exercise real registration and catch startup panics
c.Header.Set("Authorization", "Bearer dev-token")  // default headers for every request
u := servertest.Decode[User](c.Post("/users", map[string]string{"name": "Ada"}).Status(201))
c.Get("/users/99").Status(404)
c.Get("/whoami", "X-Token", "override")            // per-call headers are key, value pairs and win over c.Header
```

- Helpers: `Get`, `Delete` (path, headers...), `Post`, `Put`, `Patch` (path, body, headers...), and `Do(method, path, body, headers...)` for the rest.
- A struct, map or slice body is sent as JSON with `Content-Type: application/json`. A `string`, `[]byte` or `io.Reader` is sent as is: add `"Content-Type", "application/x-www-form-urlencoded"` for forms.
- `Status(code)` and `Decode[T]` call `t.Fatalf` with the status and body on failure. `*Response` embeds `*httptest.ResponseRecorder` (`Code`, `Header()`, `Body`). `Decode` handles JSON only.
- It tests the handler chain, not a network listener: for TLS, sockets or shutdown use `api.Serve` on a `net.Listen("tcp", "127.0.0.1:0")` listener.
