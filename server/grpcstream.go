package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
)

// GRPCServerStream registers a gRPC method that takes one message and sends any number back.
// Like every gRPC* stream it exists over gRPC only: it has no REST route and is not in the OpenAPI document.
func GRPCServerStream[I, O any](r Router, op Operation, h func(ctx context.Context, in *I, send func(*O) error) error) {
	registerStream(r, op, false, true, func(ctx context.Context, recv func() (*I, error), send func(*O) error) error {
		in, err := recv()
		if errors.Is(err, io.EOF) {
			err = NewError(http.StatusBadRequest, "missing request message")
		}
		if err != nil {
			return err
		}
		// A server stream takes exactly one request message, as a unary call does: anything after it, even a
		// truncated frame, is refused rather than ignored.
		if _, err := recv(); !errors.Is(err, io.EOF) {
			if err == nil {
				err = NewError(http.StatusBadRequest, "a server-streaming call takes exactly one message")
			}
			return err
		}
		return h(ctx, in, send)
	})
}

// GRPCClientStream registers a gRPC method that reads messages until recv returns io.EOF, then answers once.
func GRPCClientStream[I, O any](r Router, op Operation, h func(ctx context.Context, recv func() (*I, error)) (*O, error)) {
	registerStream(r, op, true, false, func(ctx context.Context, recv func() (*I, error), send func(*O) error) error {
		o, err := h(ctx, recv)
		if err != nil {
			return err
		}
		return send(o)
	})
}

// GRPCBidiStream registers a gRPC method that reads and sends messages independently. recv returns io.EOF
// when the client is done sending; the call ends when h returns.
func GRPCBidiStream[I, O any](r Router, op Operation, h func(ctx context.Context, recv func() (*I, error), send func(*O) error) error) {
	registerStream(r, op, true, true, h)
}

// registerStream adds a stream method. The method name is the CamelCase OperationID; Security, MaxBodyBytes
// (per message) and Summary apply, and the group's middleware runs once around the whole call. Messages
// are validated like a request body, and errors map to gRPC codes like those of unary calls.
func registerStream[I, O any](r Router, op Operation, client, server bool, h func(context.Context, func() (*I, error), func(*O) error) error) {
	g := r.scope()
	api := g.api
	it, ot := reflect.TypeFor[I](), reflect.TypeFor[O]()
	if op.OperationID == "" || it.Kind() != reflect.Struct || ot.Kind() != reflect.Struct || op.MCP {
		panic(fmt.Sprintf("minato: gRPC stream %q needs an OperationID, struct messages and no MCP", op.OperationID))
	}
	if op.Security == nil {
		op.Security = g.Security
	}
	if op.Security == nil {
		op.Security = api.Spec.Security
	}
	m := &grpcMethod{name: camel(op.OperationID), op: op, clientStream: client, serverStream: server,
		req: api.reg.schema(it), resp: api.reg.schema(ot), in: &input{hook: implementsValidator(it)}}
	api.checkSecurity(m.route(), op.Security)
	reg := api.reg
	m.native = routed(m.route(), chain(g.mws, api.enforce(op.Security, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := r.Context().Value(grpcCallKey{}).(*grpcCall)
		if c == nil {
			return
		}
		c.reached = true
		ctx, meta := r.Context(), w.Header()
		recv := func() (*I, error) {
			payload, code, err := c.in.next()
			if err == io.EOF {
				return nil, io.EOF
			}
			if err != nil {
				status := http.StatusBadRequest
				if code == grpcExhausted {
					status = http.StatusRequestEntityTooLarge
				}
				return nil, NewError(status, err.Error())
			}
			doc, err := reg.decodeDoc(m.req, payload, c.jsonCodec)
			if err != nil {
				return nil, NewError(http.StatusBadRequest, "invalid message: "+err.Error())
			}
			var v I
			errs := reg.validate(m.req, doc, "message", nil)
			if len(errs) == 0 {
				if err := setJSON(reflect.ValueOf(&v).Elem(), doc); err != nil {
					errs = append(errs, &ErrorDetail{Location: "message", Message: err.Error()})
				}
			}
			if len(errs) == 0 {
				errs = m.in.runValidators(ctx, reflect.ValueOf(&v).Elem(), nil)
			}
			if len(errs) > 0 {
				return nil, NewError(http.StatusUnprocessableEntity, "validation failed", errs...)
			}
			return &v, nil
		}
		send := func(o *O) error {
			if o == nil {
				o = new(O)
			}
			b, err := json.Marshal(o)
			if err != nil {
				return err
			}
			doc, err := decodeJSON(b)
			if err != nil {
				return err
			}
			payload, err := api.encodeDoc(m.resp, doc, c.jsonCodec)
			if err != nil {
				return err
			}
			return c.out.send(meta, payload)
		}
		if err := h(ctx, recv, send); err != nil {
			code, msg, details := grpcStatus(ctx, problem(ctx, err))
			c.out.finish(meta, code, msg, details)
			return
		}
		c.out.finish(meta, 0, "", nil)
	}))))
	api.addMethod(m)
}
