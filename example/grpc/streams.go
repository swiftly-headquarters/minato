package main

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/swiftly-headquarters/minato/server"
)

type Number struct {
	N int64 `json:"n" minimum:"1" maximum:"1000" doc:"A positive number"`
}

type Line struct {
	Text string `json:"text" doc:"One line of text"`
}

func registerStreams(api *server.API) {
	server.GRPCServerStream(api, server.Operation{OperationID: "Count", Summary: "Count from 1 up to n, one message each"},
		func(ctx context.Context, in *Number, send func(*Number) error) error {
			for i := int64(1); i <= in.N; i++ {
				if err := send(&Number{N: i}); err != nil {
					return err
				}
			}
			return nil
		})

	server.GRPCClientStream(api, server.Operation{OperationID: "Sum", Summary: "Add up every number the client sends"},
		func(ctx context.Context, recv func() (*Number, error)) (*Number, error) {
			var total int64
			for {
				n, err := recv()
				if errors.Is(err, io.EOF) {
					return &Number{N: total}, nil
				}
				if err != nil {
					return nil, err
				}
				total += n.N
			}
		})

	server.GRPCBidiStream(api, server.Operation{OperationID: "Shout", Summary: "Answer each line in capitals"},
		func(ctx context.Context, recv func() (*Line, error), send func(*Line) error) error {
			for {
				l, err := recv()
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				if err := send(&Line{Text: strings.ToUpper(l.Text)}); err != nil {
					return err
				}
			}
		})
}
