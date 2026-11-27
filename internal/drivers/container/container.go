package container

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/drivers"
)

// Labels spwn puts on every container and network it creates.
const (
	LabelEnv     = drivers.LabelEnv // spwn.env=<env id>
	LabelService = "spwn.service"
	LabelProject = "spwn.project"
)

// Driver runs container services through the container CLI (PRD 006).
type Driver struct {
	rt   drivers.Runtime
	pool netip.Prefix // env networks take /24 subnets from here
}

// New returns a driver that runs the container CLI through rt.
func New(rt drivers.Runtime) *Driver {
	return &Driver{rt: rt}
}

// WithSubnetPool sets the IPv4 range env networks get their /24 subnets from; an invalid prefix keeps Docker's own
// allocation.
func (d *Driver) WithSubnetPool(p netip.Prefix) *Driver {
	if p.IsValid() && p.Addr().Is4() && p.Bits() <= 24 {
		d.pool = p.Masked()
	}
	return d
}

func (d *Driver) run(ctx context.Context, cliEnv []string, stdin io.Reader, args ...string) ([]byte, error) {
	return d.rt.Run(ctx, drivers.Call{Args: args, Env: cliEnv, Stdin: stdin})
}

// Available reports whether a container engine answers (PRD 006 FR-17).
func (d *Driver) Available(ctx context.Context, cliEnv []string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := d.run(cctx, cliEnv, nil, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return fmt.Errorf("no container runtime reachable through the docker CLI: %w", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return errors.New("no container runtime reachable through the docker CLI: no server version")
	}
	return nil
}

func spec(svc drivers.Service) (*drivers.ContainerSpec, error) {
	if svc.Container == nil {
		return nil, fmt.Errorf("service %s is not a container service", svc.Name)
	}
	return svc.Container, nil
}

func target(c *drivers.ContainerSpec) string {
	if c.ID != "" {
		return c.ID
	}
	return c.Name
}

// EnvFile renders NAME=value pairs as an env file for --env-file /dev/stdin. Values with newlines cannot be
// represented and are refused.
func EnvFile(env []string) (io.Reader, error) {
	var b bytes.Buffer
	for _, kv := range env {
		if strings.ContainsAny(kv, "\n\r") {
			name, _, _ := strings.Cut(kv, "=")
			return nil, fmt.Errorf("environment variable %s contains a newline, which containers cannot receive", name)
		}
		b.WriteString(kv)
		b.WriteByte('\n')
	}
	return &b, nil
}

// EnsureImage pulls the image if the engine does not have it (PRD 006 FR-7).
func (d *Driver) EnsureImage(ctx context.Context, cliEnv []string, image string, log io.Writer) error {
	if _, err := d.run(ctx, cliEnv, nil, "image", "inspect", "--format", "{{.Id}}", image); err == nil {
		return nil
	}
	if log != nil {
		fmt.Fprintf(log, "spwn: pull     %s\n", image)
	}
	call := drivers.Call{Args: []string{"pull", "--quiet", image}, Env: cliEnv}
	if _, err := d.rt.Run(ctx, call); err != nil {
		return fmt.Errorf("pulling %s: %w", image, err)
	}
	return nil
}

// EnsureNetwork creates the env's network if it does not exist. With a subnet pool, the network gets a /24 from it:
// Docker's default pools give each network a /16 or /20 and run out after about 30 networks, which would cap the
// number of envs on a machine. The first candidate is picked by hashing name, subnets Docker already uses are
// skipped, and an overlap reported by Docker (a race) moves on to the next.
func (d *Driver) EnsureNetwork(ctx context.Context, cliEnv []string, name string, labels map[string]string) error {
	if _, err := d.run(ctx, cliEnv, nil, "network", "inspect", "--format", "{{.Id}}", name); err == nil {
		return nil
	}
	create := func(subnet string) error {
		args := []string{"network", "create"}
		if subnet != "" {
			args = append(args, "--subnet", subnet)
		}
		args = append(args, labelArgs(labels)...)
		args = append(args, name)
		_, err := d.run(ctx, cliEnv, nil, args...)
		return err
	}
	exists := func() bool {
		_, err := d.run(ctx, cliEnv, nil, "network", "inspect", "--format", "{{.Id}}", name)
		return err == nil
	}
	if !d.pool.IsValid() {
		if err := create(""); err != nil && !exists() { // two services of one env may race to create it
			return fmt.Errorf("creating network %s: %w", name, err)
		}
		return nil
	}
	used := d.usedSubnets(ctx, cliEnv)
	for _, cand := range subnetCandidates(d.pool, name) {
		if overlapsAny(cand, used) {
			continue
		}
		err := create(cand.String())
		if err == nil || exists() {
			return nil
		}
		if !isOverlap(err) {
			return fmt.Errorf("creating network %s: %w", name, err)
		}
		used = append(used, cand)
	}
	return fmt.Errorf("creating network %s: no free /24 left in the network pool %s; `spwn doctor` finds leftover "+
		"spwn networks, or set network_pool in spwn's config.toml to a larger range", name, d.pool)
}

// usedSubnets lists the IPv4 subnets of every network Docker has. Errors yield what is known; Docker's overlap
// check is the backstop.
func (d *Driver) usedSubnets(ctx context.Context, cliEnv []string) []netip.Prefix {
	out, err := d.run(ctx, cliEnv, nil, "network", "ls", "--quiet")
	if err != nil {
		return nil
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil
	}
	out, err = d.run(ctx, cliEnv, nil, append([]string{"network", "inspect", "--format",
		"{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, ids...)...)
	if err != nil {
		return nil
	}
	var used []netip.Prefix
	for _, f := range strings.Fields(string(out)) {
		if p, err := netip.ParsePrefix(f); err == nil && p.Addr().Is4() {
			used = append(used, p.Masked())
		}
	}
	return used
}

// subnetCandidates lists every /24 in pool, starting at one picked by hashing name so envs spread over the pool.
func subnetCandidates(pool netip.Prefix, name string) []netip.Prefix {
	n := 1 << (24 - pool.Bits())
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	start := int(h.Sum32() % uint32(n))
	base := pool.Addr().As4()
	b := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8
	out := make([]netip.Prefix, 0, n)
	for i := range n {
		a := b + uint32((start+i)%n)<<8
		out = append(out, netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), 0}), 24))
	}
	return out
}

func overlapsAny(p netip.Prefix, used []netip.Prefix) bool {
	for _, u := range used {
		if p.Overlaps(u) {
			return true
		}
	}
	return false
}

// isOverlap reports Docker's "Pool overlaps with other one on this address space".
func isOverlap(err error) bool {
	var re *drivers.RuntimeError
	return errors.As(err, &re) && strings.Contains(strings.ToLower(re.Stderr), "overlap")
}

func labelArgs(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, "--label", k+"="+labels[k])
	}
	return out
}

// Start creates and starts the container, replacing a leftover one of the same name (PRD 006 FR-1 to FR-6).
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	c, err := spec(svc)
	if err != nil {
		return drivers.Status{}, err
	}
	if err := d.EnsureImage(ctx, svc.Env, c.Image, c.Log); err != nil {
		return drivers.Status{}, err
	}
	if c.Network != "" {
		if err := d.EnsureNetwork(ctx, svc.Env, c.Network, map[string]string{LabelEnv: svc.EnvID}); err != nil {
			return drivers.Status{}, err
		}
	}
	_, _ = d.run(ctx, svc.Env, nil, "rm", "--force", c.Name)

	// Docker keeps container output itself, unbounded by default; the local driver rotates it (3 x 10 MB) and still
	// serves `docker logs`, which spwn logs reads.
	args := []string{"run", "--detach", "--name", c.Name,
		"--log-driver", "local", "--log-opt", "max-size=10m", "--log-opt", "max-file=3"}
	args = append(args, labelArgs(c.Labels)...)
	if c.Network != "" {
		args = append(args, "--network", c.Network)
		if c.Alias != "" {
			args = append(args, "--network-alias", c.Alias)
		}
	}
	for _, p := range c.Publish {
		args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", p.Host, p.Container))
	}
	for _, m := range c.Mounts {
		mount := "type=bind,source=" + m.Source + ",target=" + m.Target
		if m.ReadOnly {
			mount += ",readonly"
		}
		args = append(args, "--mount", mount)
	}
	for _, v := range c.Volumes {
		args = append(args, "--volume", v)
	}
	if c.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(c.CPUs, 'f', -1, 64))
	}
	if c.Memory != "" {
		args = append(args, "--memory", c.Memory)
	}
	var stdin io.Reader
	if len(c.Env) > 0 {
		if stdin, err = EnvFile(c.Env); err != nil {
			return drivers.Status{}, err
		}
		args = append(args, "--env-file", "/dev/stdin")
	}
	args = append(args, c.Image)
	args = append(args, c.Command...)
	out, err := d.run(ctx, svc.Env, stdin, args...)
	if err != nil {
		return drivers.Status{}, fmt.Errorf("starting container %s: %w", c.Name, err)
	}
	id := strings.TrimSpace(string(out))
	if i := strings.LastIndexByte(id, '\n'); i >= 0 {
		id = id[i+1:]
	}
	return drivers.Status{State: drivers.ServiceRunning, ContainerID: id}, nil
}

// Stop stops the container gracefully within the service's stop timeout, then removes it; its data stays in the
// bind mounts (PRD 006 FR-13). A missing container is not an error.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	c, err := spec(svc)
	if err != nil {
		return err
	}
	timeout := svc.StopTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	t := target(c)
	_, _ = d.run(ctx, svc.Env, nil, "stop", "--time", strconv.Itoa(int((timeout+time.Second-1)/time.Second)), t)
	if _, err := d.run(ctx, svc.Env, nil, "rm", "--force", t); err != nil && !isNoSuch(err) {
		return fmt.Errorf("removing container %s: %w", t, err)
	}
	return nil
}

// Pause freezes every process in the container (cgroup freezer).
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	c, err := spec(svc)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, svc.Env, nil, "pause", target(c))
	return err
}

// Resume thaws a paused container.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	c, err := spec(svc)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, svc.Env, nil, "unpause", target(c))
	return err
}

// Status reports the container's state.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	c, err := spec(svc)
	if err != nil {
		return drivers.Status{}, err
	}
	running, paused, err := d.State(ctx, svc.Env, target(c))
	if err != nil {
		return drivers.Status{State: drivers.ServiceStopped}, nil
	}
	st := drivers.Status{State: drivers.ServiceStopped, ContainerID: c.ID}
	switch {
	case paused:
		st.State = drivers.ServicePaused
	case running:
		st.State = drivers.ServiceRunning
	}
	return st, nil
}

// State reports whether container id is running and whether it is paused.
func (d *Driver) State(ctx context.Context, cliEnv []string, id string) (running, paused bool, err error) {
	out, err := d.run(ctx, cliEnv, nil, "container", "inspect", "--format", "{{.State.Running}} {{.State.Paused}}", id)
	if err != nil {
		return false, false, err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return false, false, fmt.Errorf("unexpected inspect output %q", out)
	}
	return f[0] == "true", f[1] == "true", nil
}

// Exec runs argv inside the container and returns its exit code (PRD 006 FR-10, FR-11).
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	c, err := spec(svc)
	if err != nil {
		return 0, err
	}
	args := []string{"exec"}
	var stdin io.Reader = req.Stdin
	if len(req.Env) > 0 {
		if req.Stdin != nil {
			return 0, errors.New("exec: cannot pass both an environment and stdin")
		}
		if stdin, err = EnvFile(req.Env); err != nil {
			return 0, err
		}
		args = append(args, "--env-file", "/dev/stdin")
	} else if req.Stdin != nil {
		args = append(args, "--interactive")
	}
	args = append(args, target(c))
	args = append(args, req.Argv...)
	stdout, stderr := req.Stdout, req.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	_, err = d.rt.Run(ctx, drivers.Call{Args: args, Env: svc.Env, Stdin: stdin, Stdout: stdout, Stderr: stderr})
	var re *drivers.RuntimeError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &re) && re.ExitCode != 125 && re.ExitCode != 126 && re.ExitCode != 127:
		return re.ExitCode, nil
	default:
		return 0, err
	}
}

// Wait blocks until the container exits and returns its exit code.
func (d *Driver) Wait(ctx context.Context, svc drivers.Service) (int, error) {
	c, err := spec(svc)
	if err != nil {
		return 0, err
	}
	out, err := d.run(ctx, svc.Env, nil, "wait", target(c))
	if err != nil {
		return 0, err
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("docker wait %s: %q", target(c), out)
	}
	return code, nil
}

// Logs writes the container's output to w: the last tail lines (all when tail < 0), then, with follow, new output
// until ctx is done (PRD 006 FR-8).
func (d *Driver) Logs(ctx context.Context, svc drivers.Service, tail int, follow bool, w io.Writer) error {
	c, err := spec(svc)
	if err != nil {
		return err
	}
	args := []string{"logs"}
	if tail >= 0 {
		args = append(args, "--tail", strconv.Itoa(tail))
	}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, target(c))
	_, err = d.rt.Run(ctx, drivers.Call{Args: args, Env: svc.Env, Stdout: w, Stderr: w})
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

// RemoveEnv removes every container, network and volume labelled for envID, plus the named env network, whatever
// the registry recorded, so a resource left by a crashed spwn is found (PRD 006 FR-16, PRD 010 FR-7).
func (d *Driver) RemoveEnv(ctx context.Context, cliEnv []string, envID, network string) error {
	label := "label=" + LabelEnv + "=" + envID
	out, err := d.run(ctx, cliEnv, nil, "ps", "--all", "--quiet", "--filter", label)
	if err != nil {
		return err
	}
	ids := strings.Fields(string(out))
	var errs []error
	if len(ids) > 0 {
		if _, err := d.run(ctx, cliEnv, nil, append([]string{"rm", "--force", "--volumes"}, ids...)...); err != nil {
			errs = append(errs, err)
		}
	}
	nets := []string{}
	if out, err := d.run(ctx, cliEnv, nil, "network", "ls", "--quiet", "--filter", label); err == nil {
		nets = strings.Fields(string(out))
	}
	if network != "" && !slices.Contains(nets, network) {
		nets = append(nets, network)
	}
	for _, n := range nets {
		if _, err := d.run(ctx, cliEnv, nil, "network", "rm", n); err != nil && !isNoSuch(err) {
			errs = append(errs, err)
		}
	}
	if out, err := d.run(ctx, cliEnv, nil, "volume", "ls", "--quiet", "--filter", label); err == nil {
		for _, v := range strings.Fields(string(out)) {
			if _, err := d.run(ctx, cliEnv, nil, "volume", "rm", "--force", v); err != nil && !isNoSuch(err) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func isNoSuch(err error) bool {
	var re *drivers.RuntimeError
	return errors.As(err, &re) && (strings.Contains(re.Stderr, "No such") || strings.Contains(re.Stderr, "not found"))
}

// SplitCommand splits a spec `command` string into words the way a POSIX shell would for plain words, single and
// double quotes, and backslash escapes; it does no expansion.
func SplitCommand(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case ch == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, fmt.Errorf("unterminated single quote in %q", s)
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			inWord = true
		case ch == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated double quote in %q", s)
			}
			inWord = true
		case ch == ' ' || ch == '\t' || ch == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(ch)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// ShellQuote quotes s for a POSIX shell.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Info describes a container spwn created, found by label.
type Info struct {
	ID      string
	Name    string
	EnvID   string
	Service string
	Running bool
	Paused  bool
}

// List returns every container carrying spwn's env label, whatever the registry says (PRD 009 FR-4).
func (d *Driver) List(ctx context.Context, cliEnv []string) ([]Info, error) {
	out, err := d.run(ctx, cliEnv, nil, "ps", "--all", "--filter", "label="+LabelEnv,
		"--format", `{{.ID}}\t{{.Names}}\t{{.Label "`+LabelEnv+`"}}\t{{.Label "`+LabelService+`"}}\t{{.State}}`)
	if err != nil {
		return nil, err
	}
	var infos []Info
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 5 {
			continue
		}
		infos = append(infos, Info{ID: f[0], Name: f[1], EnvID: f[2], Service: f[3],
			Running: f[4] == "running" || f[4] == "paused", Paused: f[4] == "paused"})
	}
	return infos, nil
}

// Network describes a network spwn created, found by label.
type Network struct {
	Name  string
	EnvID string
}

// Networks returns every network carrying spwn's env label (PRD 009 FR-4).
func (d *Driver) Networks(ctx context.Context, cliEnv []string) ([]Network, error) {
	out, err := d.run(ctx, cliEnv, nil, "network", "ls", "--filter", "label="+LabelEnv,
		"--format", `{{.Name}}\t{{.Label "`+LabelEnv+`"}}`)
	if err != nil {
		return nil, err
	}
	var nets []Network
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 2 {
			continue
		}
		nets = append(nets, Network{Name: f[0], EnvID: f[1]})
	}
	return nets, nil
}

// Volume describes a volume spwn labelled, found by label (PRD 010 FR-7).
type Volume struct {
	Name  string
	EnvID string
}

// Volumes returns every volume carrying spwn's env label: a Compose project's volumes, labelled through the override.
func (d *Driver) Volumes(ctx context.Context, cliEnv []string) ([]Volume, error) {
	out, err := d.run(ctx, cliEnv, nil, "volume", "ls", "--filter", "label="+LabelEnv,
		"--format", `{{.Name}}\t{{.Label "`+LabelEnv+`"}}`)
	if err != nil {
		return nil, err
	}
	var vols []Volume
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 2 {
			continue
		}
		vols = append(vols, Volume{Name: f[0], EnvID: f[1]})
	}
	return vols, nil
}

// RemoveVolume removes one volume; a missing one is not an error.
func (d *Driver) RemoveVolume(ctx context.Context, cliEnv []string, name string) error {
	if _, err := d.run(ctx, cliEnv, nil, "volume", "rm", "--force", name); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

// RemoveContainer force-removes one container by id or name; a missing one is not an error.
func (d *Driver) RemoveContainer(ctx context.Context, cliEnv []string, ref string) error {
	if _, err := d.run(ctx, cliEnv, nil, "rm", "--force", ref); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

// RemoveNetwork removes one network; a missing one is not an error.
func (d *Driver) RemoveNetwork(ctx context.Context, cliEnv []string, name string) error {
	if _, err := d.run(ctx, cliEnv, nil, "network", "rm", name); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

// Unpause continues a paused container (PRD 009 FR-3).
func (d *Driver) Unpause(ctx context.Context, cliEnv []string, ref string) error {
	_, err := d.run(ctx, cliEnv, nil, "unpause", ref)
	return err
}
