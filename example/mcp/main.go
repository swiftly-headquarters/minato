// Command mcp is a small notes API whose operations are also MCP tools.
//
//	go run ./example/mcp
//	claude mcp add --transport http notes http://localhost:8080/mcp
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"time"

	"github.com/swiftly-headquarters/minato/server"
)

type Note struct {
	ID   int    `json:"id"`
	Text string `json:"text" minLength:"1" maxLength:"500"`
}

var (
	mu    sync.Mutex
	notes []Note
)

type NoteOutput struct{ Body Note }

func main() {
	api := server.New("Notes", "1.0.0")
	api.MCPSessionTTL = time.Hour // clients get an Mcp-Session-Id; 0 would keep the endpoint stateless

	server.Get(api, "/notes", func(ctx context.Context, in *struct{}) (*struct{ Body []Note }, error) {
		mu.Lock()
		defer mu.Unlock()
		return &struct{ Body []Note }{append([]Note{}, notes...)}, nil
	}, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP = "listNotes", "List all notes", true
	})

	server.Get(api, "/notes/{id}", func(ctx context.Context, in *struct {
		ID int `path:"id" minimum:"1"`
	}) (*NoteOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		if in.ID > len(notes) {
			return nil, server.Error404("note not found")
		}
		return &NoteOutput{notes[in.ID-1]}, nil
	}, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP = "getNote", "Get a note by ID", true
	})

	server.Post(api, "/notes", func(ctx context.Context, in *struct {
		Body struct {
			Text string `json:"text" minLength:"1" maxLength:"500"`
		}
	}) (*NoteOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		n := Note{ID: len(notes) + 1, Text: in.Body.Text}
		notes = append(notes, n)
		return &NoteOutput{n}, nil
	}, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP, o.DefaultStatus = "addNote", "Add a note", true, 201
	})

	// An SSE route is a tool too: the events come back as a list, and a client that sends a progress token
	// and accepts text/event-stream sees each one as a progress notification while the call runs.
	server.Get(api, "/notes/events", func(ctx context.Context, in *struct{}) (*struct{ Body server.SSE }, error) {
		return &struct{ Body server.SSE }{func(ctx context.Context, send func(server.SSEEvent) error) error {
			mu.Lock()
			all := append([]Note{}, notes...)
			mu.Unlock()
			for _, n := range all {
				if err := send(server.SSEEvent{ID: strconv.Itoa(n.ID), Event: "note", Data: n}); err != nil {
					return err
				}
			}
			return nil
		}}, nil
	}, func(o *server.Operation) {
		o.OperationID, o.Summary, o.MCP = "streamNotes", "Stream every note as an event", true
	})

	// No MCP: true here, so a model can't call it. REST clients still can.
	server.Delete(api, "/notes", func(ctx context.Context, in *struct{}) (*struct{}, error) {
		mu.Lock()
		defer mu.Unlock()
		notes = nil
		return nil, nil
	}, func(o *server.Operation) { o.OperationID, o.Summary = "clearNotes", "Delete every note" })

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := api.Run(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
