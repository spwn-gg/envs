package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// startProxy runs s.ListenAndServe on an ephemeral 127.0.0.1 port and returns the bound address and a stop func
// that cancels the server's context and returns ListenAndServe's result. Cleanup stops it too.
func startProxy(t *testing.T, s *Server) (addr string, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addrc := make(chan net.Addr, 1)
	s.opts.Addr = "127.0.0.1:0"
	s.onListen = func(a net.Addr) { addrc <- a }
	errc := make(chan error, 1)
	go func() { errc <- s.ListenAndServe(ctx) }()
	select {
	case a := <-addrc:
		addr = a.String()
	case err := <-errc:
		cancel()
		t.Fatalf("ListenAndServe: %v", err)
	}
	var once sync.Once
	var stopErr error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case stopErr = <-errc:
			case <-time.After(10 * time.Second):
				stopErr = errors.New("ListenAndServe did not return within 10s of cancel")
			}
		})
		return stopErr
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("stopping proxy: %v", err)
		}
	})
	return addr, stop
}

// newClient returns an HTTP client that ignores proxy environment variables; h2c selects HTTP/2 with prior
// knowledge instead of HTTP/1.1.
func newClient(t *testing.T, h2c bool) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	if h2c {
		p := new(http.Protocols)
		p.SetUnencryptedHTTP2(true)
		tr.Protocols = p
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// get sends GET http://addr/path with the given Host header and returns status and body.
func get(t *testing.T, c *http.Client, addr, host, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s (Host %s): %v", path, host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return resp.StatusCode, string(body)
}

// textUpstream starts an upstream that answers every request with body.
func textUpstream(t *testing.T, body string) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(up.Close)
	return up
}

// closedAddr returns a 127.0.0.1 address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestRoutesByHostPerEnv(t *testing.T) {
	upA := textUpstream(t, "env aaaa")
	upB := textUpstream(t, "env bbbb")
	s := New(Options{})
	if c := s.SetRoutes([]Route{
		{Host: "web.aaaa.localhost", Upstream: upA.Listener.Addr().String(), Env: "aaaa", Service: "web", Port: "web"},
		{Host: "web.bbbb.localhost", Upstream: upB.Listener.Addr().String(), Env: "bbbb", Service: "web", Port: "web"},
		{Host: "aaaa.localhost", Upstream: upA.Listener.Addr().String(), Env: "aaaa", Service: "web", Port: "web", Default: true},
		{Host: "bbbb.localhost", Upstream: upB.Listener.Addr().String(), Env: "bbbb", Service: "web", Port: "web", Default: true},
	}); len(c) != 0 {
		t.Fatalf("unexpected conflicts: %v", c)
	}
	addr, _ := startProxy(t, s)

	tests := []struct {
		name string
		host string
		want string
	}{
		{"route env aaaa", "web.aaaa.localhost:8642", "env aaaa"},
		{"route env bbbb", "web.bbbb.localhost:8642", "env bbbb"},
		{"default env aaaa", "aaaa.localhost:8642", "env aaaa"},
		{"default env bbbb", "bbbb.localhost", "env bbbb"},
		{"upper case", "WEB.BBBB.LocalHost:8642", "env bbbb"},
		{"no port", "web.aaaa.localhost", "env aaaa"},
		{"trailing dot", "web.aaaa.localhost.:8642", "env aaaa"},
	}
	for _, proto := range []struct {
		name string
		h2c  bool
	}{{"http1", false}, {"h2c", true}} {
		c := newClient(t, proto.h2c)
		for _, tt := range tests {
			t.Run(proto.name+"/"+tt.name, func(t *testing.T) {
				code, body := get(t, c, addr, tt.host, "/")
				if code != http.StatusOK || body != tt.want {
					t.Fatalf("got %d %q, want 200 %q", code, body, tt.want)
				}
			})
		}
	}
}

func TestSetRoutesConflictsAndRoutes(t *testing.T) {
	tests := []struct {
		name          string
		in            []Route
		wantHosts     []string
		wantConflicts []Route
		wantUpstream  map[string]string
	}{
		{
			name:         "empty",
			in:           nil,
			wantHosts:    []string{},
			wantUpstream: map[string]string{},
		},
		{
			name: "sorted by host",
			in: []Route{
				{Host: "web.zzzz.localhost", Upstream: "127.0.0.1:3"},
				{Host: "api.aaaa.localhost", Upstream: "127.0.0.1:1"},
				{Host: "aaaa.localhost", Upstream: "127.0.0.1:2"},
			},
			wantHosts:    []string{"aaaa.localhost", "api.aaaa.localhost", "web.zzzz.localhost"},
			wantUpstream: map[string]string{"aaaa.localhost": "127.0.0.1:2"},
		},
		{
			name: "first wins, case-insensitive",
			in: []Route{
				{Host: "app.localhost", Upstream: "127.0.0.1:1", Env: "first"},
				{Host: "web.x.localhost", Upstream: "127.0.0.1:9", Env: "x"},
				{Host: "APP.localhost", Upstream: "127.0.0.1:2", Env: "second"},
				{Host: "app.localhost.", Upstream: "127.0.0.1:3", Env: "third"},
			},
			wantHosts: []string{"app.localhost", "web.x.localhost"},
			wantConflicts: []Route{
				{Host: "APP.localhost", Upstream: "127.0.0.1:2", Env: "second"},
				{Host: "app.localhost.", Upstream: "127.0.0.1:3", Env: "third"},
			},
			wantUpstream: map[string]string{"app.localhost": "127.0.0.1:1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New(Options{})
			conflicts := s.SetRoutes(tt.in)
			if fmt.Sprint(conflicts) != fmt.Sprint(tt.wantConflicts) {
				t.Errorf("conflicts = %v, want %v", conflicts, tt.wantConflicts)
			}
			got := s.Routes()
			hosts := []string{}
			for _, r := range got {
				hosts = append(hosts, r.Host)
				if want, ok := tt.wantUpstream[r.Host]; ok && r.Upstream != want {
					t.Errorf("%s upstream = %s, want %s", r.Host, r.Upstream, want)
				}
			}
			if fmt.Sprint(hosts) != fmt.Sprint(tt.wantHosts) {
				t.Errorf("hosts = %v, want %v", hosts, tt.wantHosts)
			}
			if len(got) > 0 {
				got[0].Host = "mutated"
				if s.Routes()[0].Host == "mutated" {
					t.Error("Routes returned the live table, not a copy")
				}
			}
		})
	}
}

func TestSetRoutesSwapKeepsInFlightRequest(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "start;")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "end")
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	oldUp := textUpstream(t, "old")
	newUp := textUpstream(t, "new")
	loser := textUpstream(t, "loser")

	s := New(Options{})
	s.SetRoutes([]Route{
		{Host: "web.slow.localhost", Upstream: slow.Listener.Addr().String(), Env: "slow", Port: "web"},
		{Host: "web.other.localhost", Upstream: oldUp.Listener.Addr().String(), Env: "other", Port: "web"},
	})
	addr, _ := startProxy(t, s)
	c := newClient(t, false)

	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "web.slow.localhost"
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, len("start;"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("reading first chunk: %v", err)
	}

	// Swap while the slow request is open: the other route moves, a fork appears, and a conflicting route loses.
	conflicts := s.SetRoutes([]Route{
		{Host: "web.slow.localhost", Upstream: slow.Listener.Addr().String(), Env: "slow", Port: "web"},
		{Host: "web.other.localhost", Upstream: newUp.Listener.Addr().String(), Env: "other", Port: "web"},
		{Host: "web.other.localhost", Upstream: loser.Listener.Addr().String(), Env: "dupe", Port: "web"},
		{Host: "web.fork.localhost", Upstream: newUp.Listener.Addr().String(), Env: "fork", Port: "web"},
	})
	if len(conflicts) != 1 || conflicts[0].Env != "dupe" {
		t.Fatalf("conflicts = %v, want the dupe route", conflicts)
	}
	for host, want := range map[string]string{"web.other.localhost": "new", "web.fork.localhost": "new"} {
		if code, body := get(t, c, addr, host, "/"); code != http.StatusOK || body != want {
			t.Errorf("%s: got %d %q, want 200 %q", host, code, body, want)
		}
	}

	// Even dropping the slow route does not cut its open request.
	s.SetRoutes(nil)
	close(release)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("in-flight request broken by swap: %v", err)
	}
	if got := string(first) + string(rest); got != "start;end" {
		t.Fatalf("in-flight body = %q, want %q", got, "start;end")
	}
	if code, _ := get(t, c, addr, "web.slow.localhost", "/"); code != http.StatusNotFound {
		t.Fatalf("removed route: got %d, want 404", code)
	}
}

func TestUnknownHostListsRoutes(t *testing.T) {
	s := New(Options{})
	s.SetRoutes([]Route{
		{Host: "web.k7mq.localhost", Upstream: "127.0.0.1:41230", Env: "k7mq", Service: "web", Port: "web"},
		{Host: "api.p2xd.localhost", Upstream: "127.0.0.1:41240", Env: "p2xd", Service: "api", Port: "http"},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://nope.localhost:8642/", nil)
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"nope.localhost",
		"api.p2xd.localhost -> 127.0.0.1:41240 (p2xd http)\nweb.k7mq.localhost -> 127.0.0.1:41230 (k7mq web)\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("404 body missing %q:\n%s", want, body)
		}
	}

	empty := New(Options{})
	rec = httptest.NewRecorder()
	empty.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no live routes") {
		t.Errorf("empty table: got %d %q", rec.Code, rec.Body.String())
	}
}

func TestStoppedUpstreamBadGateway(t *testing.T) {
	dead := closedAddr(t)
	tests := []struct {
		name    string
		route   Route
		want    []string
		notWant string
	}{
		{
			name:  "with service",
			route: Route{Host: "web.k7mq.localhost", Upstream: dead, Env: "k7mq", Service: "frontend", Port: "web"},
			want:  []string{"env:      k7mq", "service:  frontend", "port:     web", "upstream: " + dead},
		},
		{
			name:    "without service",
			route:   Route{Host: "api.k7mq.localhost", Upstream: dead, Env: "k7mq", Port: "api"},
			want:    []string{"env:      k7mq", "port:     api", "upstream: " + dead},
			notWant: "service:",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New(Options{})
			s.SetRoutes([]Route{tt.route})
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+tt.route.Host+"/", nil))
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", rec.Code)
			}
			body := rec.Body.String()
			for _, w := range tt.want {
				if !strings.Contains(body, w) {
					t.Errorf("502 body missing %q:\n%s", w, body)
				}
			}
			if tt.notWant != "" && strings.Contains(body, tt.notWant) {
				t.Errorf("502 body has %q:\n%s", tt.notWant, body)
			}
		})
	}
}

func TestUpstreamSeesOriginalHostAndForwardedHeaders(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"host":  r.Host,
			"xfh":   r.Header.Get("X-Forwarded-Host"),
			"xfp":   r.Header.Get("X-Forwarded-Proto"),
			"xff":   r.Header.Get("X-Forwarded-For"),
			"path":  r.URL.RequestURI(),
			"inbox": r.Header.Get("X-Custom"),
		})
	}))
	t.Cleanup(up.Close)
	s := New(Options{})
	s.SetRoutes([]Route{{Host: "web.k7mq.localhost", Upstream: up.Listener.Addr().String(), Env: "k7mq", Port: "web"}})
	addr, _ := startProxy(t, s)

	for _, h2c := range []bool{false, true} {
		t.Run(fmt.Sprintf("h2c=%v", h2c), func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/a/b?c=d", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "web.k7mq.localhost:8642"
			req.Header.Set("X-Custom", "kept")
			// A client-supplied X-Forwarded-Host must not survive.
			req.Header.Set("X-Forwarded-Host", "evil.example")
			resp, err := newClient(t, h2c).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var got map[string]string
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{
				"host":  "web.k7mq.localhost:8642",
				"xfh":   "web.k7mq.localhost:8642",
				"xfp":   "http",
				"xff":   "127.0.0.1",
				"path":  "/a/b?c=d",
				"inbox": "kept",
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestServerSentEventsStreamUnbuffered(t *testing.T) {
	const gap = 100 * time.Millisecond
	for _, h2c := range []bool{false, true} {
		t.Run(fmt.Sprintf("h2c=%v", h2c), func(t *testing.T) {
			// written[i] is when the upstream started writing event i.
			written := make(chan time.Time, 3)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				f := w.(http.Flusher)
				for i := range 3 {
					if i > 0 {
						time.Sleep(gap)
					}
					written <- time.Now()
					fmt.Fprintf(w, "data: event %d\n\n", i)
					f.Flush()
				}
			}))
			t.Cleanup(up.Close)
			s := New(Options{})
			s.SetRoutes([]Route{{Host: "web.sse.localhost", Upstream: up.Listener.Addr().String(), Env: "sse", Port: "web"}})
			addr, _ := startProxy(t, s)

			req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "web.sse.localhost"
			resp, err := newClient(t, h2c).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			br := bufio.NewReader(resp.Body)
			var received []time.Time
			for i := range 3 {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatalf("reading event %d: %v", i, err)
				}
				if want := fmt.Sprintf("data: event %d\n", i); line != want {
					t.Fatalf("line = %q, want %q", line, want)
				}
				received = append(received, time.Now())
				if _, err := br.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
			}
			var sent []time.Time
			for range 3 {
				sent = append(sent, <-written)
			}
			for i := range 2 {
				if !received[i].Before(sent[i+1]) {
					t.Errorf("event %d arrived at +%v, after the upstream began event %d at +%v: buffered",
						i, received[i].Sub(sent[0]), i+1, sent[i+1].Sub(sent[0]))
				}
			}
		})
	}
}

// echoUpgradeUpstream answers an Upgrade: websocket request with 101, hijacks, and echoes raw bytes.
func echoUpgradeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") ||
			!strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "expected websocket upgrade", http.StatusBadRequest)
			return
		}
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(brw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		if err := brw.Flush(); err != nil {
			return
		}
		buf := make([]byte, 1024)
		for {
			n, err := brw.Read(buf)
			if n > 0 {
				if _, werr := conn.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}))
	t.Cleanup(up.Close)
	return up
}

// dialUpgrade opens a raw connection to the proxy and completes a websocket-style upgrade for host.
func dialUpgrade(t *testing.T, addr, host string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("reading upgrade response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		t.Fatalf("upgrade response = %s %v", resp.Status, resp.Header)
	}
	return conn, br
}

func echo(t *testing.T, conn net.Conn, br *bufio.Reader, msg string) {
	t.Helper()
	if _, err := io.WriteString(conn, msg); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(br, got); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(got) != msg {
		t.Fatalf("echo = %q, want %q", got, msg)
	}
}

func TestWebsocketPassThrough(t *testing.T) {
	up := echoUpgradeUpstream(t)
	parent := Route{Host: "web.aaaa.localhost", Upstream: up.Listener.Addr().String(), Env: "aaaa", Port: "web"}
	s := New(Options{})
	s.SetRoutes([]Route{parent})
	addr, _ := startProxy(t, s)

	conn, br := dialUpgrade(t, addr, "web.aaaa.localhost:8642")
	echo(t, conn, br, "hello")

	// A fork's routes come and go while the parent's websocket stays open.
	fork := textUpstream(t, "fork")
	s.SetRoutes([]Route{parent, {Host: "web.bbbb.localhost", Upstream: fork.Listener.Addr().String(), Env: "bbbb", Port: "web"}})
	if code, body := get(t, newClient(t, false), addr, "web.bbbb.localhost", "/"); code != http.StatusOK || body != "fork" {
		t.Fatalf("fork route: got %d %q", code, body)
	}
	echo(t, conn, br, "after fork up")
	s.SetRoutes([]Route{parent})
	echo(t, conn, br, "after fork down \x00\xff binary")
}

func TestLoopbackAddr(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "", want: DefaultAddr},
		{in: "127.0.0.1:8642", want: "127.0.0.1:8642"},
		{in: "127.0.0.2:9000", want: "127.0.0.2:9000"},
		{in: "localhost:8642", want: "127.0.0.1:8642"},
		{in: "LOCALHOST:0", want: "127.0.0.1:0"},
		{in: "[::1]:8642", want: "[::1]:8642"},
		{in: "[::ffff:127.0.0.1]:8642", want: "127.0.0.1:8642"},
		{in: "0.0.0.0:0", wantErr: true},
		{in: "[::]:0", wantErr: true},
		{in: ":8642", wantErr: true},
		{in: "192.0.2.10:8642", wantErr: true},
		{in: "[fe80::1%lo0]:8642", wantErr: true},
		{in: "example.com:8642", wantErr: true},
		{in: "127.0.0.1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := loopbackAddr(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("loopbackAddr(%q) = %q, want error", tt.in, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("loopbackAddr(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestListenAndServeRefusesNonLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0"} {
		t.Run(addr, func(t *testing.T) {
			s := New(Options{Addr: addr})
			called := false
			s.onListen = func(net.Addr) { called = true }
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := s.ListenAndServe(ctx)
			if err == nil || errors.Is(err, ErrAddrInUse) {
				t.Fatalf("ListenAndServe(%s) = %v, want a non-loopback error", addr, err)
			}
			if called {
				t.Fatal("bound a listener before refusing")
			}
		})
	}
}

func TestListenAndServeAddrInUse(t *testing.T) {
	first := New(Options{})
	addr, _ := startProxy(t, first)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := New(Options{Addr: addr}).ListenAndServe(ctx)
	if !errors.Is(err, ErrAddrInUse) {
		t.Fatalf("second ListenAndServe on %s = %v, want ErrAddrInUse", addr, err)
	}
	if !strings.Contains(err.Error(), addr) {
		t.Errorf("error %q does not name %s", err, addr)
	}
}

func TestNotReachableOnNonLoopbackAddresses(t *testing.T) {
	s := New(Options{})
	addr, _ := startProxy(t, s)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	// Prove the server is up on loopback before probing elsewhere.
	if code, _ := get(t, newClient(t, false), addr, "x.localhost", "/"); code != http.StatusNotFound {
		t.Fatalf("loopback probe: got %d, want 404", code)
	}

	ifaddrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	probed := 0
	for _, a := range ifaddrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || ipnet.IP.IsUnspecified() {
			continue
		}
		// IPv6 link-local addresses need a zone to dial; the rest are dialable as is.
		if ipnet.IP.To4() == nil && ipnet.IP.IsLinkLocalUnicast() {
			continue
		}
		target := net.JoinHostPort(ipnet.IP.String(), port)
		probed++
		t.Run(target, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", target, time.Second)
			if err == nil {
				_ = conn.Close()
				t.Fatalf("proxy reachable on non-loopback address %s", target)
			}
		})
	}
	if probed == 0 {
		t.Skip("no non-loopback addresses on this machine")
	}
}

func TestGracefulShutdown(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, "done")
	}))
	t.Cleanup(slow.Close)
	ws := echoUpgradeUpstream(t)
	s := New(Options{})
	s.SetRoutes([]Route{
		{Host: "web.slow.localhost", Upstream: slow.Listener.Addr().String(), Env: "slow", Port: "web"},
		{Host: "ws.slow.localhost", Upstream: ws.Listener.Addr().String(), Env: "slow", Port: "ws"},
	})
	addr, stop := startProxy(t, s)

	conn, br := dialUpgrade(t, addr, "ws.slow.localhost")
	echo(t, conn, br, "ping")

	type result struct {
		code int
		body string
		err  error
	}
	resc := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
		req.Host = "web.slow.localhost"
		resp, err := (&http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			resc <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		resc <- result{code: resp.StatusCode, body: string(b), err: err}
	}()
	time.Sleep(100 * time.Millisecond) // let the slow request reach the upstream

	start := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("ListenAndServe after cancel = %v, want nil", err)
	}
	if d := time.Since(start); d > shutdownGrace {
		t.Errorf("shutdown took %v, longer than the %v grace", d, shutdownGrace)
	}
	if r := <-resc; r.err != nil || r.code != http.StatusOK || r.body != "done" {
		t.Fatalf("in-flight request across shutdown: %+v, want 200 done", r)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Fatal("proxy still accepting connections after shutdown")
	}
	// The upgraded connection is closed too, not leaked.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("websocket still open after shutdown")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("websocket not closed within 5s of shutdown")
	}
}

func TestParkedRouteAnswers503AndReportsActivity(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	s := New(Options{OnRequest: func(r Route) {
		mu.Lock()
		seen = append(seen, r.Env)
		mu.Unlock()
	}})
	up := textUpstream(t, "live")
	s.SetRoutes([]Route{
		{Host: "web.k7mq.localhost", Env: "k7mq", Port: "web", Parked: true},
		{Host: "web.abcd.localhost", Upstream: strings.TrimPrefix(up.URL, "http://"), Env: "abcd", Port: "web"},
	})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://web.k7mq.localhost:8642/x", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "`spwn lock --env k7mq`") ||
		strings.Count(strings.TrimSpace(rec.Body.String()), "\n") != 0 {
		t.Errorf("parked: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://web.abcd.localhost:8642/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("live route: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://nope.localhost:8642/", nil))
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, ",") != "k7mq,abcd" {
		t.Errorf("activity reported for %v", seen)
	}
}
