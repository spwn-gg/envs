package logtail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DefaultLines is how many trailing lines are printed when Options.Lines is 0.
const DefaultLines = 200

// pollInterval is how often Follow checks the files for new output.
const pollInterval = 200 * time.Millisecond

// chunkSize is how much of a file is read at a time when scanning backwards.
const chunkSize = 64 << 10

// Options selects what to tail.
type Options struct {
	// Dir is the env's .spwn/logs directory.
	Dir string
	// Services limits output to these services; empty means every *.log file
	// in Dir.
	Services []string
	// Lines is how many trailing (matching) lines of each file to print first:
	// 0 means DefaultLines and a negative value means none.
	Lines int
	// Follow keeps reading as the files grow, until ctx is done.
	Follow bool
	// Grep keeps only lines matching this regular expression.
	Grep string
}

type source struct {
	name   string
	path   string
	prefix string
	offset int64
	part   []byte
}

// Tail writes the selected log lines to w. Lines are prefixed "service | " when
// more than one file is shown. Without Follow it returns after the trailing
// lines; with Follow it streams appended lines until ctx is done and then
// returns nil. A named service without a log file is an error unless
// following, in which case its lines are shown once the file appears.
func Tail(ctx context.Context, opts Options, w io.Writer) error {
	var re *regexp.Regexp
	if opts.Grep != "" {
		var err error
		if re, err = regexp.Compile(opts.Grep); err != nil {
			return fmt.Errorf("grep pattern: %w", err)
		}
	}
	srcs, err := sources(opts)
	if err != nil {
		return err
	}
	n := opts.Lines
	if n == 0 {
		n = DefaultLines
	}
	for _, s := range srcs {
		lines, size, err := lastLines(s.path, n, re)
		if errors.Is(err, fs.ErrNotExist) {
			if !opts.Follow && len(opts.Services) > 0 {
				return fmt.Errorf("no log for service %q yet", s.name)
			}
			continue
		}
		if err != nil {
			return err
		}
		s.offset = size
		for _, l := range lines {
			if _, err := io.WriteString(w, s.prefix+l+"\n"); err != nil {
				return err
			}
		}
	}
	if !opts.Follow {
		return nil
	}
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		if len(opts.Services) == 0 {
			srcs = addNew(opts, srcs)
		}
		for _, s := range srcs {
			if err := s.poll(re, w); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func sources(opts Options) ([]*source, error) {
	var names []string
	if len(opts.Services) > 0 {
		for _, s := range opts.Services {
			if s == "" || strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
				return nil, fmt.Errorf("invalid service name %q", s)
			}
			names = append(names, s)
		}
	} else {
		var err error
		if names, err = logNames(opts.Dir); err != nil {
			return nil, err
		}
	}
	srcs := make([]*source, 0, len(names))
	for _, n := range names {
		srcs = append(srcs, &source{name: n, path: filepath.Join(opts.Dir, n+".log")})
	}
	setPrefixes(srcs, len(opts.Services) == 0 || len(opts.Services) > 1)
	return srcs, nil
}

func logNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing logs: %w", err)
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".log"); ok && !e.IsDir() && n != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names, nil
}

// setPrefixes labels lines when several files may be shown.
func setPrefixes(srcs []*source, multi bool) {
	multi = multi && len(srcs) > 1
	for _, s := range srcs {
		s.prefix = ""
		if multi {
			s.prefix = s.name + " | "
		}
	}
}

// addNew picks up log files created after Tail started (all-services mode).
func addNew(opts Options, srcs []*source) []*source {
	names, err := logNames(opts.Dir)
	if err != nil {
		return srcs
	}
	have := map[string]bool{}
	for _, s := range srcs {
		have[s.name] = true
	}
	added := false
	for _, n := range names {
		if !have[n] {
			srcs = append(srcs, &source{name: n, path: filepath.Join(opts.Dir, n+".log")})
			added = true
		}
	}
	if added {
		setPrefixes(srcs, true)
	}
	return srcs
}

// poll writes the complete lines appended since the last poll.
func (s *source) poll(re *regexp.Regexp, w io.Writer) error {
	f, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() < s.offset {
		s.offset, s.part = 0, nil // truncated or replaced
	}
	if fi.Size() == s.offset {
		return nil
	}
	if _, err := f.Seek(s.offset, io.SeekStart); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, fi.Size()-s.offset))
	if err != nil {
		return err
	}
	s.offset += int64(len(b))
	data := append(s.part, b...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(data[:i]), "\r")
		data = data[i+1:]
		if re != nil && !re.MatchString(line) {
			continue
		}
		if _, err := io.WriteString(w, s.prefix+line+"\n"); err != nil {
			return err
		}
	}
	s.part = append([]byte(nil), data...)
	return nil
}

// lastLines returns up to n trailing lines of path that match re (all lines
// when re is nil), reading backwards in chunks, and the file size they were
// read from. An unterminated last line counts as a line.
func lastLines(path string, n int, re *regexp.Regexp) ([]string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := fi.Size()
	if n < 0 || size == 0 {
		return nil, size, nil
	}
	var rev []string // matching lines, newest first
	var carry []byte // start of a line whose beginning lies in an earlier chunk
	pos := size
	first := true
	for pos > 0 && len(rev) < n {
		read := int64(chunkSize)
		if pos < read {
			read = pos
		}
		pos -= read
		buf := make([]byte, read)
		if _, err := f.ReadAt(buf, pos); err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, err
		}
		data := append(buf, carry...)
		if first {
			data = bytes.TrimSuffix(data, []byte("\n"))
			first = false
		}
		for len(rev) < n {
			i := bytes.LastIndexByte(data, '\n')
			if i < 0 {
				break
			}
			rev = appendMatch(rev, data[i+1:], re)
			data = data[:i]
		}
		carry = append([]byte(nil), data...)
	}
	if pos == 0 && len(rev) < n && len(carry) > 0 {
		rev = appendMatch(rev, carry, re)
	}
	lines := make([]string, len(rev))
	for i, l := range rev {
		lines[len(rev)-1-i] = l
	}
	return lines, size, nil
}

func appendMatch(rev []string, line []byte, re *regexp.Regexp) []string {
	s := strings.TrimRight(string(line), "\r")
	if re != nil && !re.MatchString(s) {
		return rev
	}
	return append(rev, s)
}
