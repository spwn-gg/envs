package probe

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
)

// ErrTimeout is returned (wrapped) when a check does not pass within its
// Timeout.
var ErrTimeout = errors.New("readiness check timed out")

// Kind is the type of a readiness check.
type Kind string

// Readiness check kinds, as in spwn.toml's healthcheck = { ... }.
const (
	KindHTTP Kind = "http"
	KindTCP  Kind = "tcp"
	KindCmd  Kind = "cmd"
	KindLog  Kind = "log"
)

// Defaults from the spec.
const (
	DefaultTimeout  = 60 * time.Second
	DefaultInterval = 500 * time.Millisecond
	requestTimeout  = 2 * time.Second
)

// Check is one readiness check with its targets resolved.
type Check struct {
	Kind Kind
	// Target is a full URL (http), host:port (tcp), a shell command (cmd) or a
	// regular expression (log).
	Target string
	// Env and Dir are the environment and working directory for cmd checks.
	Env []string
	Dir string
	// LogPath is the service log a log check reads, from byte LogOffset, so
	// lines from an earlier run never match.
	LogPath   string
	LogOffset int64
	// Interval and Timeout default to 500ms and 60s.
	Interval time.Duration
	Timeout  time.Duration
	// Func, when set, performs one attempt of the check instead of the built-in one for Kind; Kind and Target
	// still name the check in errors. The engine uses it for cmd and log checks of container services, which run
	// inside the container (PRD 006 FR-10).
	Func func(ctx context.Context) error
}

// Wait polls c until it passes, its Timeout elapses (an error wrapping
// ErrTimeout that names the check and its last failure), or ctx is done.
func Wait(ctx context.Context, c Check) error {
	interval, timeout := c.Interval, c.Timeout
	if interval <= 0 {
		interval = DefaultInterval
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	var re *regexp.Regexp
	if c.Kind == KindLog {
		var err error
		if re, err = regexp.Compile(c.Target); err != nil {
			return fmt.Errorf("log check %q: %w", c.Target, err)
		}
	}
	switch c.Kind {
	case KindHTTP, KindTCP, KindCmd, KindLog:
	default:
		return fmt.Errorf("unknown readiness check kind %q", c.Kind)
	}

	deadline := time.Now().Add(timeout)
	tctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	lp := &logProgress{offset: c.LogOffset}
	// Poll fast at first, since most services become ready within milliseconds, then back off to interval.
	wait := min(25*time.Millisecond, interval)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var last error
	for {
		last = once(tctx, c, re, lp)
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s check %q: %w", c.Kind, c.Target, ctx.Err())
		case <-tctx.Done():
			return fmt.Errorf("%s check %q not ready after %v (last: %v): %w", c.Kind, c.Target, timeout, last, ErrTimeout)
		case <-timer.C:
		}
		wait = min(wait*2, interval)
		timer.Reset(wait)
	}
}

func once(ctx context.Context, c Check, re *regexp.Regexp, lp *logProgress) error {
	if c.Func != nil {
		return c.Func(ctx)
	}
	switch c.Kind {
	case KindHTTP:
		return checkHTTP(ctx, c.Target)
	case KindTCP:
		return checkTCP(ctx, c.Target)
	case KindCmd:
		return checkCmd(ctx, c)
	default:
		return lp.check(c.LogPath, re)
	}
}

var httpClient = &http.Client{
	// A redirect is itself a sign of readiness; never follow it.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
}

func checkHTTP(ctx context.Context, url string) error {
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func checkTCP(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: requestTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

func checkCmd(ctx context.Context, c Check) error {
	p, err := osproc.Start(osproc.Command{Path: "/bin/sh", Args: []string{"-c", c.Target}, Env: c.Env, Dir: c.Dir})
	if err != nil {
		return err
	}
	select {
	case <-p.Done():
	case <-ctx.Done():
		_ = osproc.StopGroup(context.Background(), p.ID.PGID, syscall.SIGKILL, time.Second)
		p.Wait()
		return ctx.Err()
	}
	code, err := p.Wait()
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit status %d", code)
	}
	return nil
}

// logProgress scans a log incrementally so each poll reads only new lines.
type logProgress struct {
	offset  int64
	partial []byte
}

func (lp *logProgress) check(path string, re *regexp.Regexp) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() < lp.offset {
		// The log was truncated or replaced; start over.
		lp.offset, lp.partial = 0, nil
	}
	if _, err := f.Seek(lp.offset, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for {
		chunk, err := r.ReadBytes('\n')
		lp.offset += int64(len(chunk))
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			line := append(lp.partial, bytes.TrimRight(chunk, "\r\n")...)
			lp.partial = nil
			if re.Match(line) {
				return nil
			}
		} else if len(chunk) > 0 {
			lp.partial = append(lp.partial, chunk...)
			// An unterminated last line can already match.
			if re.Match(lp.partial) {
				return nil
			}
		}
		if err == io.EOF {
			return fmt.Errorf("no line matching %q yet", re.String())
		}
		if err != nil {
			return err
		}
	}
}
