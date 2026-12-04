package main

import (
	"context"
	"time"

	"github.com/swiftlylabs/minato/example/store"
	"github.com/swiftlylabs/minato/middleware"
	"github.com/swiftlylabs/minato/server"
	"github.com/swiftlylabs/minato/web"
)

func registerOps(api *server.API, metrics *middleware.Metrics) {
	server.Handle(api, "GET /healthz", web.Live())
	server.Handle(api, "GET /readyz", web.ReadyFor(api, 2*time.Second, map[string]web.Check{
		"store": func(context.Context) error { store.Count(); return nil },
	}))
	server.Handle(api, "GET /metrics", metrics)
}
