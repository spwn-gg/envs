package proxy

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// DefaultAddr is the default proxy listen address.
const DefaultAddr = "127.0.0.1:8642"

// Route maps one <route>.<slug>.localhost host to a port.
type Route struct {
	Slug string
	Name string
	Port int
}

// Options configures a Server.
type Options struct {
	// Addr must be a 127.0.0.1 address.
	Addr string
}

// Server is the reverse proxy.
type Server struct {
	opts Options
}

// New returns a Server with an empty route table.
func New(opts Options) *Server {
	return &Server{opts: opts}
}

// SetRoutes replaces the route table.
func (s *Server) SetRoutes(routes []Route) error {
	return spwnerr.NotImplemented("proxy.SetRoutes")
}

// ListenAndServe binds Addr and serves until ctx is done.
func (s *Server) ListenAndServe(ctx context.Context) error {
	return spwnerr.NotImplemented("proxy")
}

// ParseHost splits a Host header such as api.k3f9.localhost:8642 into route
// name and slug.
func ParseHost(host string) (name, slug string, err error) {
	return "", "", spwnerr.NotImplemented("proxy.ParseHost")
}
