package proxy

import (
	"context"
	"errors"
	"net/http"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// DefaultAddr is where the proxy listens unless user config says otherwise (PRD 008 FR-1).
const DefaultAddr = "127.0.0.1:8642"

// ErrAddrInUse means the listen address is taken by another process (PRD 008 FR-8).
var ErrAddrInUse = errors.New("proxy address in use")

// Route maps one host name to one env's upstream port (PRD 008 FR-2, FR-3).
type Route struct {
	// Host is the full host name, lower-case, without a port: "web.k7mq.localhost".
	Host string `json:"host"`
	// Upstream is "127.0.0.1:<host port>".
	Upstream string `json:"upstream"`
	// Env is the env's slug; Service and Port name what serves it.
	Env     string `json:"env"`
	Service string `json:"service,omitempty"`
	Port    string `json:"port"`
	// Default marks the env's short URL, <slug>.<domain>.
	Default bool `json:"default,omitempty"`
}

// Options configures a Server.
type Options struct {
	// Addr must be a loopback address; default DefaultAddr.
	Addr string
}

// Server is the machine's preview proxy.
type Server struct {
	opts Options
}

// New returns a server with no routes.
func New(opts Options) *Server {
	return &Server{opts: opts}
}

// SetRoutes atomically replaces the route table. Open connections are not dropped. When two routes claim one host,
// the first in the slice wins and the others are returned as conflicts (PRD 008 edge case).
func (s *Server) SetRoutes(routes []Route) (conflicts []Route) {
	return nil
}

// Routes returns the current route table, sorted by host.
func (s *Server) Routes() []Route {
	return nil
}

// Handler is the proxy's HTTP handler, for tests and for serving on a listener the caller owns.
func (s *Server) Handler() http.Handler {
	return http.NotFoundHandler()
}

// ListenAndServe binds Addr (refusing any non-loopback address) and serves until ctx is done, then shuts down
// gracefully. A taken address returns an error wrapping ErrAddrInUse.
func (s *Server) ListenAndServe(ctx context.Context) error {
	return spwnerr.NotImplemented("proxy")
}
