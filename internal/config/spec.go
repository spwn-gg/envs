package config

import (
	"sort"
	"time"
)

// This file is the typed form of spwn.toml v1 (product_requirements/spec/spwn-toml-v1.md), Compose-shaped since
// PRD 014. It is the contract between the parser (feature 001) and every consumer (engine, drivers, hooks,
// agentctx, mcp). Load returns a Spec with every spec default already applied, so consumers never test for zero
// values; fields documented as "resolved" are filled by Load from other fields.
//
// The file puts everything a service uses on the service (ports, volume mounts, environment, secrets, profiles,
// post_start and pre_stop); the Spec keeps the flat Ports slice and Volumes map the engine and drivers read, each
// entry carrying its owning service (PRD 014, internal Spec recommendation).

// Spec is a fully loaded, validated and defaulted spwn.toml.
type Spec struct {
	// File is the path of the spwn.toml that was loaded; Root is its directory (the worktree root).
	File string
	Root string

	Version int
	// Name defaults to the base name of Root.
	Name string
	// Include lists the files merged before this one, as written. ComposeFiles are the Compose files among them,
	// absolute, in order (PRD 010); their services are in Services with Driver compose.
	Include      []string
	ComposeFiles []string
	// Shell is how run strings are executed, split into argv; default ["sh", "-c"].
	Shell []string

	// Ports in declaration order (file order of services, then of each service's ports). Offset is resolved
	// (declaration order unless set) and unique; Service is the owner.
	Ports []Port
	Proxy Proxy
	// Hooks by point, each in file order. Points with no hooks are absent.
	Hooks    map[HookPoint][]Hook
	Services map[string]*Service
	// Volumes are the named volumes, declared under [volumes.<name>] or implied by a service's volumes entry.
	Volumes map[string]*Volume
	// Snapshots are golden snapshots, by name.
	Snapshots map[string]*Snapshot
	Fork      Fork
	// Secrets by name, one [secrets.<NAME>] table each.
	Secrets map[string]*Secret
	EnvFile EnvFile
	Agent   Agent
	Limits  Limits
	// Profiles are the profile names the file's services declare, sorted (resolved).
	Profiles     []string
	Integrations Integrations
	Remote       Remote

	// Origin maps a dotted key path (e.g. "services.api.healthcheck.http") to where it was set.
	Origin map[string]Position
}

// Position returns where key was set, falling back to the nearest ancestor key that was, then to the file's first
// line; it is how checks outside the parser report a spwn.toml file:line.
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

// HasCompose reports whether the spec runs services of an included Compose file.
func (s *Spec) HasCompose() bool {
	for _, svc := range s.Services {
		if svc.Driver == DriverCompose {
			return true
		}
	}
	return false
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

// VolumeNames returns the volume names sorted.
func (s *Spec) VolumeNames() []string {
	names := make([]string, 0, len(s.Volumes))
	for n := range s.Volumes {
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

// PortsOf returns the ports a service declares, in declaration order.
func (s *Spec) PortsOf(service string) []Port {
	var out []Port
	for _, p := range s.Ports {
		if p.Service == service {
			out = append(out, p)
		}
	}
	return out
}

// VolumesOf returns the named volumes a service mounts, sorted by name.
func (s *Spec) VolumesOf(service string) []*Volume {
	var out []*Volume
	for _, n := range s.VolumeNames() {
		if v := s.Volumes[n]; v.Service == service {
			out = append(out, v)
		}
	}
	return out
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

// Port is one entry of a service's ports array.
type Port struct {
	Name string
	// Service is the service that listens on it (resolved).
	Service string
	// Target is the container port; 0 for a host process.
	Target int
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

// Hook is one [[hooks.<point>]] entry: a command on the host.
type Hook struct {
	Point HookPoint
	// Name defaults to the run string, truncated to 40 characters.
	Name string
	Run  string
	// DependsOn names services that must be healthy (post_start done) before the hook runs; provision hooks only.
	DependsOn []string
	// WorkingDir is a template; default "{{ worktree.path }}".
	WorkingDir  string
	Environment map[string]string
	Inputs      []string
	Timeout     time.Duration // default 10m
	OnFail      OnFail        // default abort
	// Secrets names the secrets injected into the hook's environment.
	Secrets []string
	// Disabled is set when a layer set this hook to false (R22); disabled hooks never run.
	Disabled bool
}

// Driver is how a service runs, inferred from its keys.
type Driver string

// Service drivers.
const (
	DriverProcess   Driver = "process"   // run
	DriverContainer Driver = "container" // image
	DriverCompose   Driver = "compose"   // a service of an included Compose file (PRD 010)
	DriverExternal  Driver = "external"  // url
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
	Name   string
	Driver Driver
	// DependsOn names services, or provision hooks by name, that must be ready or finished first.
	DependsOn []string
	// Healthcheck is nil when the service has no readiness checks.
	Healthcheck *Healthcheck
	Environment map[string]string
	Restart     Restart // default on-failure
	// Secrets names the secrets injected into the service's environment.
	Secrets []string
	// Profiles are the profiles the service belongs to; empty means always on.
	Profiles []string
	// PostStart and PreStop run inside the service (container and compose services only).
	PostStart []ServiceHook
	PreStop   []ServiceHook

	// process
	Run             string
	WorkingDir      string        // template; default "{{ worktree.path }}"
	StopSignal      string        // default "SIGTERM"
	StopGracePeriod time.Duration // default 10s

	// container and compose: container port -> named port (resolved from the service's ports).
	PortMap map[int]string
	// container
	Image   string
	Command string
	// Volumes are the bind mounts of the service's volumes array, passed through to the driver unchanged; named
	// volumes are in Spec.Volumes with Service set to this service.
	Volumes []string
	CPUs    float64
	Memory  string

	// external
	URL string
}

// ServiceHookKind is which of a service's lifecycle hook arrays an entry belongs to.
type ServiceHookKind string

// Service lifecycle hook kinds.
const (
	PostStart ServiceHookKind = "post_start"
	PreStop   ServiceHookKind = "pre_stop"
)

// ServiceHook is one [[services.<name>.post_start]] or [[services.<name>.pre_stop]] entry: a command inside the
// service's container.
type ServiceHook struct {
	Service string
	Kind    ServiceHookKind
	// Name defaults to the command, truncated to 40 characters.
	Name        string
	Command     string
	Environment map[string]string
	Inputs      []string
	Timeout     time.Duration // default 10m
	OnFail      OnFail        // default abort
	Secrets     []string
}

// Healthcheck is a service's readiness checks; every non-empty check must pass.
type Healthcheck struct {
	HTTP     string // path or full URL
	TCP      string // named port
	Cmd      string
	Log      string        // regular expression
	Timeout  time.Duration // default 60s
	Interval time.Duration // default 500ms
}

// VolumeKind is a volume's kind.
type VolumeKind string

// Volume kinds.
const (
	VolumeDir    VolumeKind = "dir"
	VolumeSQLite VolumeKind = "sqlite"
)

// Volume is a named volume: a [volumes.<name>] table (or the defaults, when a service mounts a name with no
// table) plus the owner and mount from the one service's volumes entry that names it.
type Volume struct {
	Name string
	Kind VolumeKind // default dir
	// Service is the owning service (resolved from the mount).
	Service string
	// Mount is the path inside the owner's container; empty for a host process, which uses {{ volumes.<name>.path }}.
	Mount string
	// ReadOnly is set by a ":ro" suffix on the mount.
	ReadOnly bool
	Path     string // template; default "{{ state.dir }}/data/<name>"
	// Source is "empty" (default) or "snapshot:<name>".
	Source  string
	Fork    string // auto (default), snapshot, clone, copy, empty, shared
	Quiesce string // auto (default), pause, stop, checkpoint, none
	URL     string // template; empty when unset
}

// SourceSnapshot returns the golden snapshot named by Source, or "" when the source is empty.
func (v *Volume) SourceSnapshot() string {
	const prefix = "snapshot:"
	if len(v.Source) > len(prefix) && v.Source[:len(prefix)] == prefix {
		return v.Source[len(prefix):]
	}
	return ""
}

// Snapshot is a [snapshots.<name>] entry.
type Snapshot struct {
	Name     string
	From     string   // "empty" (default) or another snapshot's name
	Volumes  []string // default: every named volume
	Services []string // default: the owners of the captured volumes and what they depend on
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

// Secret is a [secrets.<NAME>] table. Exactly one of Environment, File, Ref and Generate is set.
type Secret struct {
	Name string
	// Environment is the variable read from the invoking shell; default the secret's own name.
	Environment string
	// File is a dotenv file the key of the same name is read from.
	File string
	// Ref is a provider reference: op://, doppler://, infisical://, vault:// or cmd:<command>.
	Ref string
	// Generate asks for a fresh random value per env.
	Generate bool
	Required bool // default true
}

// Source names the secret's source: "environment", "file", "ref" or "generate".
func (s *Secret) Source() string {
	switch {
	case s.Generate:
		return "generate"
	case s.Ref != "":
		return "ref"
	case s.File != "":
		return "file"
	}
	return "environment"
}

// EnvFile is the [env_file] table.
type EnvFile struct {
	Path        string // default ".spwn/env"
	Format      string // "dotenv" (default) or "json"
	Environment map[string]string
	// Secrets names the secrets written into the file; empty by default.
	Secrets []string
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
