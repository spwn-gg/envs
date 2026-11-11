package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// DefaultAddr is where the proxy listens unless user config says otherwise (PRD 008 FR-1).
const DefaultAddr = "127.0.0.1:8642"

// ErrAddrInUse means the listen address is taken by another process (PRD 008 FR-8).
var ErrAddrInUse = errors.New("proxy address in use")

const (
	// shutdownGrace is how long ListenAndServe waits for in-flight requests after ctx is done.
	shutdownGrace = 5 * time.Second
	// readHeaderTimeout bounds only the request line and headers, so long polls, server-sent events and
	// websockets are never cut off by the proxy.
	readHeaderTimeout = 10 * time.Second
	// idleTimeout closes keep-alive connections that sit between requests; it never applies mid-request.
	idleTimeout = 2 * time.Minute
	// dialTimeout bounds connecting to an upstream; a refused connection fails at once regardless.
	dialTimeout = 10 * time.Second
)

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
	// Parked marks an env parked by the env lock: its host answers 503 with how to activate it, and the proxy never
	// activates it (PRD 013 FR-11). Upstream is empty.
	Parked bool `json:"parked,omitempty"`
}

// Options configures a Server.
type Options struct {
	// Addr must be a loopback address; default DefaultAddr.
	Addr string
	// OnRequest, when set, is called for every request that matches a route, before it is answered: activity that
	// renews the env lock's lease (PRD 013 FR-6). It must not block.
	OnRequest func(Route)
}

// Server is the machine's preview proxy.
type Server struct {
	opts   Options
	table  atomic.Pointer[routeTable]
	proxy  *httputil.ReverseProxy
	handle http.Handler

	// onListen, when set, is called with the bound address before serving. Tests use it to learn an ephemeral
	// port.
	onListen func(net.Addr)
}

// routeTable is an immutable snapshot of the routes; SetRoutes swaps in a new one.
type routeTable struct {
	byHost map[string]Route
	sorted []Route
}

// routeKey is the context key carrying the matched Route from ServeHTTP to the ReverseProxy hooks.
type routeKey struct{}

// New returns a server with no routes.
func New(opts Options) *Server {
	s := &Server{opts: opts}
	s.table.Store(&routeTable{byHost: map[string]Route{}})
	transport := &http.Transport{
		// Never consult HTTP_PROXY and friends: upstreams are local ports from the route table only.
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	}
	s.proxy = &httputil.ReverseProxy{
		Rewrite:       rewrite,
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler:  badGateway,
	}
	s.handle = http.HandlerFunc(s.serveHTTP)
	return s
}

// SetRoutes atomically replaces the route table. Open connections are not dropped. When two routes claim one host,
// the first in the slice wins and the others are returned as conflicts (PRD 008 edge case).
func (s *Server) SetRoutes(routes []Route) (conflicts []Route) {
	t := &routeTable{byHost: make(map[string]Route, len(routes))}
	for _, r := range routes {
		key := normalizeHost(r.Host)
		if _, taken := t.byHost[key]; taken {
			conflicts = append(conflicts, r)
			continue
		}
		r.Host = key
		t.byHost[key] = r
		t.sorted = append(t.sorted, r)
	}
	sort.Slice(t.sorted, func(i, j int) bool { return t.sorted[i].Host < t.sorted[j].Host })
	s.table.Store(t)
	return conflicts
}

// Routes returns the current route table, sorted by host.
func (s *Server) Routes() []Route {
	t := s.table.Load()
	out := make([]Route, len(t.sorted))
	copy(out, t.sorted)
	return out
}

// Handler is the proxy's HTTP handler, for tests and for serving on a listener the caller owns.
func (s *Server) Handler() http.Handler {
	return s.handle
}

// serveHTTP looks the request's host up in the current table and forwards it, or answers 404.
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	t := s.table.Load()
	route, ok := t.byHost[normalizeHost(r.Host)]
	if !ok {
		notFound(w, r, t.sorted)
		return
	}
	if s.opts.OnRequest != nil {
		s.opts.OnRequest(route)
	}
	if route.Parked {
		parked(w, route)
		return
	}
	s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeKey{}, route)))
}

// rewrite points the outbound request at the matched route's upstream, keeping the original Host header and
// setting X-Forwarded-For, X-Forwarded-Host and X-Forwarded-Proto (PRD 008 FR-6).
func rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(routeKey{}).(Route)
	pr.Out.URL.Scheme = "http"
	pr.Out.URL.Host = route.Upstream
	pr.Out.Host = pr.In.Host
	pr.SetXForwarded()
}

// notFound answers a request for an unknown host with the live routes (PRD 008 FR-4).
func notFound(w http.ResponseWriter, r *http.Request, routes []Route) {
	var b strings.Builder
	fmt.Fprintf(&b, "spwn preview proxy: no route for host %q\n\n", r.Host)
	if len(routes) == 0 {
		b.WriteString("no live routes\n")
	} else {
		b.WriteString("live routes:\n")
		for _, rt := range routes {
			fmt.Fprintf(&b, "%s -> %s (%s %s)\n", rt.Host, rt.Upstream, rt.Env, rt.Port)
		}
	}
	plainText(w, http.StatusNotFound, b.String())
}

// parked answers a request for a parked env with how to activate it (PRD 013 FR-11).
func parked(w http.ResponseWriter, route Route) {
	plainText(w, http.StatusServiceUnavailable, fmt.Sprintf(
		"spwn preview proxy: env %s is parked (another env holds the env lock); activate it with `spwn lock --env %s`\n",
		route.Env, route.Env))
}

// badGateway answers a request whose upstream did not respond, naming what should have (PRD 008 FR-4).
func badGateway(w http.ResponseWriter, r *http.Request, err error) {
	route, _ := r.Context().Value(routeKey{}).(Route)
	var b strings.Builder
	fmt.Fprintf(&b, "spwn preview proxy: upstream for %s is not answering\n\n", route.Host)
	fmt.Fprintf(&b, "env:      %s\n", route.Env)
	if route.Service != "" {
		fmt.Fprintf(&b, "service:  %s\n", route.Service)
	}
	fmt.Fprintf(&b, "port:     %s\n", route.Port)
	fmt.Fprintf(&b, "upstream: %s\n", route.Upstream)
	fmt.Fprintf(&b, "error:    %v\n", err)
	plainText(w, http.StatusBadGateway, b.String())
}

func plainText(w http.ResponseWriter, code int, body string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

// normalizeHost lower-cases a Host header value and drops any port, IPv6 brackets and trailing dot.
func normalizeHost(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	h = strings.TrimSuffix(h, ".")
	return strings.ToLower(h)
}

// ListenAndServe binds Addr (refusing any non-loopback address) and serves until ctx is done, then shuts down
// gracefully. A taken address returns an error wrapping ErrAddrInUse.
func (s *Server) ListenAndServe(ctx context.Context) error {
	addr, err := loopbackAddr(s.opts.Addr)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("proxy: listening on %s: %w: %w", addr, ErrAddrInUse, err)
		}
		return fmt.Errorf("proxy: listening on %s: %w", addr, err)
	}
	if s.onListen != nil {
		s.onListen(ln.Addr())
	}
	return s.serve(ctx, ln)
}

// serve runs the HTTP server on ln until ctx is done, then shuts it down with a grace period. Requests still open
// after the grace period, and upgraded connections such as websockets, are closed.
func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	// Request contexts derive from base, so cancelling it ends upgraded connections the ReverseProxy has hijacked,
	// which Shutdown does not track.
	base, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBase()

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           s.handle,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		Protocols:         protocols,
		BaseContext:       func(net.Listener) context.Context { return base },
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return fmt.Errorf("proxy: serving on %s: %w", ln.Addr(), err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	cancelBase()
	if shutdownErr != nil {
		_ = srv.Close()
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("proxy: serving on %s: %w", ln.Addr(), err)
	}
	return nil
}

// loopbackAddr validates addr (defaulting to DefaultAddr) and returns the address to bind. The host must be a
// loopback IP literal or "localhost", which binds 127.0.0.1 without consulting the resolver.
func loopbackAddr(addr string) (string, error) {
	if addr == "" {
		addr = DefaultAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("proxy: listen address %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return net.JoinHostPort("127.0.0.1", port), nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || !ip.Unmap().IsLoopback() {
		return "", fmt.Errorf("proxy: listen address %q is not loopback; the proxy binds 127.0.0.0/8 or ::1 only", addr)
	}
	return net.JoinHostPort(ip.Unmap().String(), port), nil
}
