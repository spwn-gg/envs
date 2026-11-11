package config

import (
	"sort"
	"time"
)

// This file is the typed form of spwn.toml v1 (product_requirements/spec/spwn-toml-v1.md). It is the contract
// between the parser (feature 001) and every consumer (engine, drivers, hooks, agentctx, mcp). Load returns a Spec
// with every spec default already applied, so consumers never test for zero values; fields documented as
// "resolved" are filled by Load from other fields.

// Spec is a fully loaded, validated and defaulted spwn.toml.
type Spec struct {
	// File is the path of the spwn.toml that was loaded; Root is its directory (the worktree root).
	File string
	Root string

	Version int
	// Name defaults to the base name of Root.
	Name string
	// Shell is how run strings are executed, split into argv; default ["sh", "-c"].
	Shell []string

	// Ports in declaration order. Offset is resolved (declaration order unless set) and unique.
	Ports []Port
	Proxy Proxy
	// Hooks by point, each in file order. Points with no hooks are absent.
	Hooks    map[HookPoint][]Hook
	Services map[string]*Service
	Compose  Compose
	Data     map[string]*Data
	// Snapshots are golden snapshots, by name.
	Snapshots    map[string]*Snapshot
	Fork         Fork
	Secrets      Secrets
	EnvFile      EnvFile
	Agent        Agent
	Limits       Limits
	Profiles     map[string]Profile
	Integrations Integrations
	Remote       Remote

	// Origin maps a dotted key path (e.g. "services.api.ready.http") to where it was set.
	Origin map[string]Position
}

// Position returns where key was set, falling back to the nearest ancestor key that was, then to the file's first
// line; it is how checks outside the parser (such as the Compose project's) report a spwn.toml file:line.
func (s *Spec) Position(key string) Position {
	for p := key; ; p = parentPath(p) {
		if pos, ok := s.Origin[p]; ok {
			return pos
		}
		if p == "" {
			return Position{File: s.File, Line: 1, Column: 1}
		}
	}
}

// ServiceNames returns the service names sorted, for deterministic iteration.
func (s *Spec) ServiceNames() []string {
	names := make([]string, 0, len(s.Services))
	for n := range s.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Port returns the named port and whether it exists.
func (s *Spec) Port(name string) (Port, bool) {
	for _, p := range s.Ports {
		if p.Name == name {
			return p, true
		}
	}
	return Port{}, false
}

// BlockSize is the number of host ports an env of this spec needs: the named ports rounded up to 10, and at least
// one past the highest offset.
func (s *Spec) BlockSize() int {
	n := len(s.Ports)
	for _, p := range s.Ports {
		if p.Offset+1 > n {
			n = p.Offset + 1
		}
	}
	if n == 0 {
		return 10
	}
	return (n + 9) / 10 * 10
}

// Protocol is a named port's protocol.
type Protocol string

// Port protocols.
const (
	ProtocolHTTP Protocol = "http"
	ProtocolTCP  Protocol = "tcp"
)

// Port is a [ports.<name>] entry.
type Port struct {
	Name string
	// Env is the variable the host port is exported as; default "<NAME>_PORT" (upper-cased name).
	Env string
	// Offset is the fixed position in the env's block (resolved).
	Offset   int
	Protocol Protocol
	// Route is the proxy route name; empty when the port has no route (tcp, or proxy = false).
	Route string
}

// Proxy is the [proxy] table.
type Proxy struct {
	Enabled bool   // default true
	Domain  string // default "localhost"
	Host    string // template; default "{{ route }}.{{ env.slug }}.{{ domain }}"
	Listen  int    // default 8642
}

// HookPoint names a point in the lifecycle where hooks run.
type HookPoint string

// Hook points, in the spec's order.
const (
	HookCreate      HookPoint = "create"
	HookProvision   HookPoint = "provision"
	HookReady       HookPoint = "ready"
	HookPreFork     HookPoint = "pre_fork"
	HookPostFork    HookPoint = "post_fork"
	HookPreSnapshot HookPoint = "pre_snapshot"
	HookPostReset   HookPoint = "post_reset"
	HookTeardown    HookPoint = "teardown"
)

// HookPoints lists every hook point in the spec's order.
var HookPoints = []HookPoint{HookCreate, HookProvision, HookReady, HookPreFork, HookPostFork, HookPreSnapshot, HookPostReset, HookTeardown}

// OnFail says whether a failing hook fails the env.
type OnFail string

// OnFail values.
const (
	OnFailAbort OnFail = "abort"
	OnFailWarn  OnFail = "warn"
)

// Hook is one [[hooks.<point>]] entry.
type Hook struct {
	Point HookPoint
	// Name defaults to the run string, truncated to 40 characters.
	Name string
	Run  string
	// Cwd is a template; default "{{ worktree.path }}".
	Cwd string
	// In is a service name to run inside; empty means the host.
	In      string
	Env     map[string]string
	Inputs  []string
	Timeout time.Duration // default 10m
	OnFail  OnFail        // default abort
	Secrets bool
	// Disabled is set when a layer set this hook to false (R22); disabled hooks never run.
	Disabled bool
}

// Driver is how a service runs, inferred from its keys.
type Driver string

// Service drivers.
const (
	DriverProcess   Driver = "process"   // run
	DriverContainer Driver = "container" // image
	DriverCompose   Driver = "compose"   // compose
	DriverExternal  Driver = "external"  // url
)

// Stage orders services relative to provision hooks.
type Stage string

// Stages.
const (
	StageInfra Stage = "infra"
	StageApp   Stage = "app"
)

// Restart is a service's restart policy.
type Restart string

// Restart policies.
const (
	RestartNo        Restart = "no"
	RestartOnFailure Restart = "on-failure"
)

// Service is a [services.<name>] entry.
type Service struct {
	Name      string
	Driver    Driver
	Stage     Stage // default app
	DependsOn []string
	// Ready is nil when the service has no readiness checks.
	Ready   *Ready
	Env     map[string]string
	Data    string
	Restart Restart // default on-failure
	Secrets bool

	// process
	Run         string
	Cwd         string        // template; default "{{ worktree.path }}"
	StopSignal  string        // default "SIGTERM"
	StopTimeout time.Duration // default 10s

	// container and compose: container port -> named port.
	PortMap map[int]string
	// container
	Image   string
	Command string
	Volumes []string
	CPUs    float64
	Memory  string

	// compose: the service name in the Compose file.
	ComposeService string

	// external
	URL string
}

// Ready is a service's readiness checks; every non-empty check must pass.
type Ready struct {
	HTTP     string // path or full URL
	TCP      string // named port
	Cmd      string
	Log      string        // regular expression
	Timeout  time.Duration // default 60s
	Interval time.Duration // default 500ms
}

// Compose is the [compose] table.
type Compose struct {
	Files   []string // default ["docker-compose.yml"]
	Project string   // template; default "{{ name }}-{{ env.slug }}"
	Include string   // "listed" (default) or "all"
}

// DataKind is a data entry's kind.
type DataKind string

// Data kinds.
const (
	DataDir    DataKind = "dir"
	DataSQLite DataKind = "sqlite"
)

// Data is a [data.<name>] entry.
type Data struct {
	Name    string
	Kind    DataKind
	Service string
	Path    string // template; default "{{ state.dir }}/data/<name>"
	Mount   string
	// Source is "empty" (default) or "snapshot:<name>".
	Source  string
	Fork    string // auto (default), snapshot, clone, copy, empty, shared
	Quiesce string // auto (default), pause, stop, checkpoint, none
	URL     string // template; empty when unset
}

// SourceSnapshot returns the golden snapshot named by Source, or "" when the source is empty.
func (d *Data) SourceSnapshot() string {
	const prefix = "snapshot:"
	if len(d.Source) > len(prefix) && d.Source[:len(prefix)] == prefix {
		return d.Source[len(prefix):]
	}
	return ""
}

// Snapshot is a [snapshots.<name>] entry.
type Snapshot struct {
	Name     string
	From     string   // "empty" (default) or another snapshot's name
	Data     []string // default: every data entry
	Services []string // default: every infra service
	Steps    []string
	Inputs   []string
	Keep     int    // default 3
	Stale    string // "rebuild" (default) or "use"
}

// Fork is the [fork] table.
type Fork struct {
	Worktree    string // "clone" (default), "branch", "shared"
	Branch      string // template; default "spwn/{{ env.slug }}"
	RerunCreate bool   // resolved: false for clone, true otherwise, unless set
}

// Secrets is the [secrets] table.
type Secrets struct {
	Provider string // default "env"
	File     string // default ".env.secrets"
	Run      string
	Refs     map[string]string
	Generate []string
	Required bool // default true
}

// EnvFile is the [env_file] table.
type EnvFile struct {
	Path           string // default ".spwn/env"
	Format         string // "dotenv" (default) or "json"
	Vars           map[string]string
	IncludeSecrets bool
}

// Agent is the [agent] table.
type Agent struct {
	Tools        []string // default: every tool except env_destroy
	MaxForks     int      // default 4
	ExecServices []string // default: every non-external service
	LogsTail     int      // default 200
	ContextFile  string   // default ".spwn/AGENT.md"
	IncludeIn    []string
	Notes        string
}

// Limits is the [limits] table.
type Limits struct {
	MaxEnvs int // default 8
	// Active caps how many envs of the repo run at once (PRD 013 FR-1); 0, the default, means no cap and no lock.
	Active int
	// LockIdle is how long a lock holder may be silent before its lock is released (PRD 013 FR-6); default 30m.
	LockIdle time.Duration
	Idle     time.Duration // default 4h
	TTL      time.Duration // default 7d
	CPUs     float64
	Memory   string
}

// Profile is a [profiles.<name>] table: a partial spwn.toml, kept raw until layering ships (R22).
type Profile struct {
	Name string
	Raw  map[string]any
}

// Integrations is the [integrations] table.
type Integrations struct {
	ClaudeCode bool
	Herdr      bool
	Cursor     bool
}

// Remote is the reserved [remote] table; parsed and ignored by the open-source CLI.
type Remote struct {
	Server    string
	Placement string
	Pool      int
	Registry  string
}
