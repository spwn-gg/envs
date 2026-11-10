// Package drivertest provides a fake container runtime for tests that must not touch real infrastructure
// (CLAUDE.md): it records every CLI call and simulates enough engine state for the container driver.
package drivertest

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strings"
	"sync"

	"github.com/spwn-gg/envs/internal/drivers"
)

// Call is one recorded CLI call.
type Call struct {
	Args  []string
	Stdin string
}

// Fake is an in-memory docker CLI.
type Fake struct {
	mu         sync.Mutex
	Calls      []Call
	images     map[string]bool
	networks   map[string]bool
	netLabels  map[string]map[string]string
	subnets    map[string]netip.Prefix // by network name
	containers map[string]*container   // by name
	nextID     int

	// Down makes `version` fail, as with no engine running.
	Down bool
	// ExecExit, when set, decides the exit code of `exec` calls (by argv after the container).
	ExecExit func(container string, argv []string) int
	// Logs is what `logs` prints for a container name.
	Logs map[string]string
	// ExitCodes, when a container's name is a key, make `wait` return that code at once (the container "exited").
	ExitCodes map[string]int
	// OnRun, when set, decides by container name whether a new container exits at once, and with what code.
	OnRun func(name string) (exitCode int, exited bool)
	// AllLogs is what `logs` prints for any container not in Logs.
	AllLogs string
}

type container struct {
	id, name string
	labels   map[string]string
	running  bool
	paused   bool
	done     chan struct{}
}

// New returns a fake with no images, networks or containers.
func New() *Fake {
	return &Fake{images: map[string]bool{}, networks: map[string]bool{}, netLabels: map[string]map[string]string{},
		subnets: map[string]netip.Prefix{}, containers: map[string]*container{},
		Logs: map[string]string{}, ExitCodes: map[string]int{}}
}

var _ drivers.Runtime = (*Fake)(nil)

// Commands returns the recorded argv, one string per call, for golden comparisons.
func (f *Fake) Commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.Calls))
	for i, c := range f.Calls {
		out[i] = strings.Join(c.Args, " ")
	}
	return out
}

// Running reports the names of running containers.
func (f *Fake) Running() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n, c := range f.containers {
		if c.running {
			out = append(out, n)
		}
	}
	return out
}

func (f *Fake) find(ref string) *container {
	if c, ok := f.containers[ref]; ok {
		return c
	}
	for _, c := range f.containers {
		if c.id == ref {
			return c
		}
	}
	return nil
}

func noSuch(args []string, what string) error {
	return &drivers.RuntimeError{Args: args, ExitCode: 1, Stderr: "Error: No such " + what}
}

// Run implements drivers.Runtime.
func (f *Fake) Run(ctx context.Context, c drivers.Call) ([]byte, error) {
	stdin := ""
	if c.Stdin != nil {
		b, _ := io.ReadAll(c.Stdin)
		stdin = string(b)
	}
	f.mu.Lock()
	f.Calls = append(f.Calls, Call{Args: append([]string(nil), c.Args...), Stdin: stdin})
	args := c.Args
	out, wait, err := f.handle(args)
	f.mu.Unlock()
	if wait != nil {
		select {
		case <-wait.done:
			f.mu.Lock()
			code := f.ExitCodes[wait.name]
			f.mu.Unlock()
			return []byte(fmt.Sprintf("%d\n", code)), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if c.Stdout != nil && out != "" {
		_, _ = io.WriteString(c.Stdout, out)
		return nil, err
	}
	return []byte(out), err
}

func (f *Fake) handle(args []string) (string, *container, error) {
	if len(args) == 0 {
		return "", nil, fmt.Errorf("no args")
	}
	last := args[len(args)-1]
	switch args[0] {
	case "version":
		if f.Down {
			return "", nil, &drivers.RuntimeError{Args: args, ExitCode: 1, Stderr: "Cannot connect to the Docker daemon"}
		}
		return "29.3.0\n", nil, nil
	case "image":
		if f.images[last] {
			return "sha256:fake\n", nil, nil
		}
		return "", nil, noSuch(args, "image: "+last)
	case "pull":
		f.images[last] = true
		return "", nil, nil
	case "network":
		switch args[1] {
		case "inspect":
			if len(args) > 3 && strings.Contains(args[3], "IPAM") {
				var lines []string
				for _, name := range args[4:] {
					if p, ok := f.subnets[name]; ok {
						lines = append(lines, p.String()+" ")
					} else {
						lines = append(lines, "")
					}
				}
				return strings.Join(lines, "\n"), nil, nil
			}
			if f.networks[last] {
				return "net-" + last + "\n", nil, nil
			}
			return "", nil, noSuch(args, "network: "+last)
		case "create":
			labels := map[string]string{}
			var subnet netip.Prefix
			for i := 2; i < len(args)-1; i++ {
				switch args[i] {
				case "--label":
					k, v, _ := strings.Cut(args[i+1], "=")
					labels[k] = v
				case "--subnet":
					subnet = netip.MustParsePrefix(args[i+1])
				}
			}
			if subnet.IsValid() {
				for _, other := range f.subnets {
					if other.Overlaps(subnet) {
						return "", nil, &drivers.RuntimeError{Args: args, ExitCode: 1,
							Stderr: "Error response from daemon: Pool overlaps with other one on this address space"}
					}
				}
				f.subnets[last] = subnet
			}
			f.networks[last] = true
			f.netLabels[last] = labels
			return "net-" + last + "\n", nil, nil
		case "ls":
			if len(args) > 2 && args[2] == "--quiet" {
				names := make([]string, 0, len(f.networks))
				for name := range f.networks {
					names = append(names, name)
				}
				sort.Strings(names)
				return strings.Join(names, "\n"), nil, nil
			}
			var lines []string
			for name := range f.networks {
				if env, ok := f.netLabels[name]["spwn.env"]; ok {
					lines = append(lines, name+"\t"+env)
				}
			}
			sort.Strings(lines)
			return strings.Join(lines, "\n"), nil, nil
		case "rm":
			if !f.networks[last] {
				return "", nil, noSuch(args, "network: "+last)
			}
			delete(f.networks, last)
			delete(f.subnets, last)
			return "", nil, nil
		}
	case "rm":
		for _, ref := range args[1:] {
			if strings.HasPrefix(ref, "-") {
				continue
			}
			if c := f.find(ref); c != nil {
				if c.running {
					close(c.done)
				}
				delete(f.containers, c.name)
			}
		}
		return "", nil, nil
	case "run":
		name, labels := "", map[string]string{}
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--name":
				name = args[i+1]
			case "--label":
				k, v, _ := strings.Cut(args[i+1], "=")
				labels[k] = v
			}
		}
		f.nextID++
		c := &container{id: fmt.Sprintf("cid%04d", f.nextID), name: name, labels: labels, running: true, done: make(chan struct{})}
		f.containers[name] = c
		if f.OnRun != nil {
			if code, exited := f.OnRun(name); exited {
				f.ExitCodes[name] = code
			}
		}
		if _, exited := f.ExitCodes[name]; exited {
			c.running = false
			close(c.done)
		}
		return c.id + "\n", nil, nil
	case "container":
		c := f.find(last)
		if c == nil {
			return "", nil, noSuch(args, "container: "+last)
		}
		return fmt.Sprintf("%t %t\n", c.running, c.paused), nil, nil
	case "stop":
		if c := f.find(last); c != nil && c.running {
			c.running = false
			close(c.done)
		}
		return "", nil, nil
	case "pause", "unpause":
		c := f.find(last)
		if c == nil {
			return "", nil, noSuch(args, "container: "+last)
		}
		c.paused = args[0] == "pause"
		return "", nil, nil
	case "wait":
		c := f.find(last)
		if c == nil {
			return "", nil, noSuch(args, "container: "+last)
		}
		return "", c, nil
	case "exec":
		i := 1
		for i < len(args) && strings.HasPrefix(args[i], "-") {
			if args[i] == "--env-file" {
				i++
			}
			i++
		}
		c := f.find(args[i])
		if c == nil || !c.running {
			return "", nil, &drivers.RuntimeError{Args: args, ExitCode: 1, Stderr: "Error: container is not running"}
		}
		if c.paused {
			return "", nil, &drivers.RuntimeError{Args: args, ExitCode: 1, Stderr: "Error: container is paused"}
		}
		code := 0
		if f.ExecExit != nil {
			code = f.ExecExit(c.name, args[i+1:])
		}
		if code != 0 {
			return "", nil, &drivers.RuntimeError{Args: args, ExitCode: code}
		}
		return "", nil, nil
	case "logs":
		c := f.find(last)
		if c == nil {
			return "", nil, noSuch(args, "container: "+last)
		}
		if l, ok := f.Logs[c.name]; ok {
			return l, nil, nil
		}
		return f.AllLogs, nil, nil
	case "ps":
		filter, format := "", ""
		for i := range args {
			switch args[i] {
			case "--filter":
				filter = strings.TrimPrefix(args[i+1], "label=")
			case "--format":
				format = args[i+1]
			}
		}
		k, v, hasValue := strings.Cut(filter, "=")
		var lines []string
		for _, c := range f.containers {
			lv, ok := c.labels[k]
			if !ok || (hasValue && lv != v) {
				continue
			}
			if format == "" {
				lines = append(lines, c.id)
				continue
			}
			state := "exited"
			switch {
			case c.paused:
				state = "paused"
			case c.running:
				state = "running"
			}
			lines = append(lines, strings.Join([]string{c.id, c.name, c.labels["spwn.env"], c.labels["spwn.service"], state}, "\t"))
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n"), nil, nil
	}
	return "", nil, fmt.Errorf("fake runtime: unhandled %v", args)
}

// AddNetwork registers a network that spwn did not create, such as one of the user's own, with its subnet.
func (f *Fake) AddNetwork(name, subnet string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks[name] = true
	f.netLabels[name] = map[string]string{}
	if subnet != "" {
		f.subnets[name] = netip.MustParsePrefix(subnet)
	}
}

// Subnet returns the subnet a network was created with.
func (f *Fake) Subnet(name string) (netip.Prefix, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.subnets[name]
	return p, ok
}
