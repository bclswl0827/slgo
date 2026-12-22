package slgo

import (
	"github.com/bclswl0827/slgo/handlers"
)

type Compression uint8

const (
	CompressionNone Compression = iota
	CompressionSteim1
	CompressionSteim2
)

type handler interface {
	Callback(*handlers.SeedLinkClient, handlers.SeedLinkProvider, handlers.SeedLinkConsumer, ...string) error
	Fallback(*handlers.SeedLinkClient, handlers.SeedLinkProvider, handlers.SeedLinkConsumer, ...string)
}

type SeedLinkCommand struct {
	Handler handler
	HasArgs bool
}

type SeedLinkServer struct {
	hooks handlers.SeedLinkHooks
	// StreamOptions is copied to each connection. Configure before Start.
	StreamOptions handlers.StreamOptions
	Provider      handlers.SeedLinkProvider
	Consumer      handlers.SeedLinkConsumer
}
