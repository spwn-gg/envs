package config

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	identRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	envVarRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	labelRE  = nameRE
)

// topLevelKeys are the keys a spwn.toml may contain, in the spec's order.
var topLevelKeys = []string{
	"version", "name", "extends", "shell", "ports", "proxy", "hooks", "services", "compose", "data", "snapshots",
	"fork", "secrets", "env_file", "agent", "limits", "profiles", "integrations", "remote",
}

// mcpTools are the tools [agent].tools may list.
// mcpTools lists every MCP tool; env_destroy, off by default, stays last. env_lock and env_unlock are on by default
// and the server hides them while [limits].active is 0 (PRD 013).
var mcpTools = []string{"env_status", "env_logs", "env_exec", "env_reset", "env_snapshot", "env_fork", "env_lock",
	"env_unlock", "env_destroy"}

// Driver-specific service keys.
var driverKeys = map[Driver][]string{
	DriverProcess:   {"run", "cwd", "stop_signal", "stop_timeout"},
	DriverContainer: {"image", "command", "ports", "volumes", "cpus", "memory"},
	DriverCompose:   {"compose", "ports"},
	DriverExternal:  {"url"},
}

// driverKey is the key that selects each driver.
var driverKey = map[Driver]string{DriverProcess: "run", DriverContainer: "image", DriverCompose: "compose", DriverExternal: "url"}

var signals = map[string]bool{"SIGHUP": true, "SIGINT": true, "SIGQUIT": true, "SIGKILL": true, "SIGUSR1": true, "SIGUSR2": true, "SIGTERM": true}

// decodeSpec turns the decoded document into a Spec with defaults applied. It returns nil when the document cannot be
// read as spec version 1 at all.
func (d *decoder) decodeSpec(raw map[string]any, root string) *Spec {
	top := d.table("", raw)
	s := &Spec{
		Root:      root,
		Hooks:     map[HookPoint][]Hook{},
		Services:  map[string]*Service{},
		Data:      map[string]*Data{},
		Snapshots: map[string]*Snapshot{},
		Profiles:  map[string]Profile{},
	}

	if !top.has("version") {
		d.add(SeverityError, "version", Position{File: d.file, Line: 1, Column: 1}, "is required; this spwn reads version = 1")
	} else if v := top.integer("version", 0, 0, 1<<31); v != 1 {
		if v != 0 {
			d.errorf("version", "unsupported version %d; this spwn reads version = 1", v)
		}
		return nil
	}
	s.Version = 1

	s.Name = top.str("name", "")
	if s.Name == "" {
		s.Name = defaultName(root)
	} else if !nameRE.MatchString(s.Name) {
		d.errorf("name", "%q must be lowercase letters, digits and dashes, since it is used in URLs and Compose project names", s.Name)
	}
	if top.has("extends") {
		d.errorf("extends", "is not supported in this version of spwn; inline the shared settings")
	}
	s.Shell = strings.Fields(top.str("shell", "sh -c"))
	if len(s.Shell) == 0 {
		d.errorf("shell", "must not be empty")
		s.Shell = []string{"sh", "-c"}
	}

	d.decodePorts(top.sub("ports"), s)
	d.decodeProxy(top.sub("proxy"), s)
	hookSecrets := d.decodeHooks(top.sub("hooks"), s)
	disabled := d.decodeServices(top.sub("services"), s)
	d.decodeCompose(top.sub("compose"), s)
	dataOrder := d.decodeData(top.sub("data"), s)
	d.decodeSnapshots(top.sub("snapshots"), s, dataOrder)
	d.decodeFork(top.sub("fork"), s)
	d.decodeSecrets(top.sub("secrets"), s)
	d.decodeEnvFile(top.sub("env_file"), s)
	d.decodeAgent(top.sub("agent"), s)
	d.decodeLimits(top.sub("limits"), s)
	d.decodeProfiles(top.sub("profiles"), s)
	d.decodeIntegrations(top.sub("integrations"), s)
	d.decodeRemote(top.sub("remote"), s)
	top.finish()

	d.validate(s, disabled)
	d.checkTemplates(s, raw, hookSecrets)
	return s
}

// defaultName derives a project name from the worktree directory.
func defaultName(root string) string {
	base := strings.ToLower(filepath.Base(root))
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		return "spwn"
	}
	return name
}

func defaultPortEnv(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_PORT"
}

func (d *decoder) decodePorts(pt *tbl, s *Spec) {
	type portDecl struct {
		Port
		explicit bool
	}
	var decls []portDecl
	for _, name := range pt.entries() {
		path := pt.key(name)
		t := d.table(path, pt.m[name])
		if !identRE.MatchString(name) {
			d.errorf(path, "port name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		p := portDecl{Port: Port{Name: name}}
		p.Env = t.str("env", defaultPortEnv(name))
		if t.has("offset") {
			p.Offset = t.integer("offset", -1, 0, 65535)
			p.explicit = p.Offset >= 0
		}
		p.Protocol = Protocol(t.enum("protocol", "http", "http", "tcp"))
		if p.Protocol == ProtocolHTTP {
			p.Route = name
		}
		if v, ok := t.declare("proxy"); ok {
			switch x := v.(type) {
			case bool:
				if x {
					d.errorf(t.key("proxy"), "must be a route name or false")
				} else {
					p.Route = ""
				}
			case string:
				if p.Protocol == ProtocolTCP {
					d.errorf(t.key("proxy"), "only http ports get a proxy route; remove proxy or set protocol = \"http\"")
				} else {
					p.Route = x
				}
			default:
				d.errorf(t.key("proxy"), "must be a route name or false, got %s", typeName(v))
			}
		}
		t.finish()
		decls = append(decls, p)
	}

	block := (len(decls) + 9) / 10 * 10
	used := map[int]string{}
	for _, p := range decls {
		if !p.explicit {
			continue
		}
		path := joinPath("ports."+p.Name, "offset")
		switch {
		case p.Offset >= block:
			d.errorf(path, "offset %d is outside the port block; with %d ports the block has offsets 0-%d", p.Offset, len(decls), block-1)
		case used[p.Offset] != "":
			d.errorf(path, "offset %d is already used by port %q", p.Offset, used[p.Offset])
		default:
			used[p.Offset] = p.Name
		}
	}
	next := 0
	envs := map[string]string{}
	routes := map[string]string{}
	for i := range decls {
		p := &decls[i]
		if !p.explicit {
			for used[next] != "" {
				next++
			}
			p.Offset = next
			used[next] = p.Name
		}
		path := "ports." + p.Name
		if !envVarRE.MatchString(p.Env) {
			d.errorf(joinPath(path, "env"), "%q is not a valid environment variable name", p.Env)
		} else if other := envs[p.Env]; other != "" {
			d.errorf(joinPath(path, "env"), "%q is already used by port %q", p.Env, other)
		} else {
			envs[p.Env] = p.Name
		}
		if p.Route != "" {
			if !labelRE.MatchString(p.Route) {
				d.errorf(path, "route %q is not a valid hostname label; set proxy to a name such as \"api\", or to false", p.Route)
			} else if other := routes[p.Route]; other != "" {
				d.errorf(path, "route %q is already used by port %q", p.Route, other)
			} else {
				routes[p.Route] = p.Name
			}
		}
		s.Ports = append(s.Ports, p.Port)
	}
}

func (d *decoder) decodeProxy(t *tbl, s *Spec) {
	s.Proxy = Proxy{
		Enabled: t.boolean("enabled", true),
		Domain:  t.str("domain", "localhost"),
		Host:    t.str("host", "{{ route }}.{{ env.slug }}.{{ domain }}"),
		Listen:  t.integer("listen", 8642, 1, 65535),
	}
	t.finish()
}

// decodeHooks fills s.Hooks and returns, by hook path ("hooks.create[0]"), whether that hook has secrets = true.
func (d *decoder) decodeHooks(ht *tbl, s *Spec) map[string]bool {
	secrets := map[string]bool{}
	points := make([]string, len(HookPoints))
	for i, p := range HookPoints {
		points[i] = string(p)
	}
	for _, point := range ht.entries() {
		path := ht.key(point)
		if !contains(points, point) {
			d.errorf(path, "unknown hook point %q%s; hook points are %s", point, suggest(point, points), quoteList(points))
			continue
		}
		v := ht.m[point]
		if b, ok := v.(bool); ok && !b {
			d.warnf(path, "hooks.%s = false only makes sense in a profile or spwn.local.toml; these hooks are disabled", point)
			continue
		}
		arr, ok := v.([]any)
		if !ok {
			d.errorf(path, "must be an array of tables written [[hooks.%s]], got %s", point, typeName(v))
			continue
		}
		for i, e := range arr {
			hp := elem(path, i)
			t := d.table(hp, e)
			h := Hook{Point: HookPoint(point)}
			if t.require("run") {
				h.Run = t.str("run", "")
				if strings.TrimSpace(h.Run) == "" {
					d.errorf(t.key("run"), "must not be empty")
				}
			}
			h.Name = t.str("name", defaultHookName(h.Run))
			h.Cwd = t.str("cwd", "{{ worktree.path }}")
			h.In = t.str("in", "")
			h.Env = t.strMap("env")
			d.checkEnvNames(t.key("env"), h.Env)
			h.Inputs = t.list("inputs")
			h.Timeout = t.duration("timeout", 10*time.Minute)
			h.OnFail = OnFail(t.enum("on_fail", string(OnFailAbort), string(OnFailAbort), string(OnFailWarn)))
			h.Secrets = t.boolean("secrets", false)
			t.finish()
			secrets[hp] = h.Secrets
			s.Hooks[h.Point] = append(s.Hooks[h.Point], h)
		}
	}
	return secrets
}

// defaultHookName is the first line of run, cut to 40 characters.
func defaultHookName(run string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(run), "\n", 2)[0])
	if r := []rune(line); len(r) > 40 {
		return string(r[:40])
	}
	return line
}

// decodeServices fills s.Services and returns the names of services disabled with false.
func (d *decoder) decodeServices(st *tbl, s *Spec) map[string]bool {
	disabled := map[string]bool{}
	for _, name := range st.entries() {
		path := st.key(name)
		v := st.m[name]
		if b, ok := v.(bool); ok {
			if b {
				d.errorf(path, "must be a table or false")
			} else {
				d.warnf(path, "services.%s = false only makes sense in a profile or spwn.local.toml; the service is disabled", name)
				disabled[name] = true
			}
			continue
		}
		if !identRE.MatchString(name) {
			d.errorf(path, "service name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		t := d.table(path, v)
		svc := &Service{Name: name}

		var present []Driver
		for _, drv := range []Driver{DriverProcess, DriverContainer, DriverCompose, DriverExternal} {
			if t.has(driverKey[drv]) {
				present = append(present, drv)
			}
		}
		switch len(present) {
		case 1:
			svc.Driver = present[0]
		case 0:
			d.errorf(path, "needs exactly one of run, image, compose or url")
		default:
			keys := make([]string, len(present))
			for i, drv := range present {
				keys[i] = driverKey[drv]
			}
			d.errorf(path, "sets %s; a service needs exactly one of run, image, compose or url", strings.Join(keys, " and "))
		}

		svc.Stage = Stage(t.enum("stage", string(StageApp), string(StageInfra), string(StageApp)))
		svc.DependsOn = t.list("depends_on")
		if t.has("ready") {
			svc.Ready = d.decodeReady(t.sub("ready"))
		}
		svc.Env = t.strMap("env")
		d.checkEnvNames(t.key("env"), svc.Env)
		svc.Data = t.str("data", "")
		svc.Restart = Restart(t.enum("restart", string(RestartOnFailure), string(RestartNo), string(RestartOnFailure)))
		svc.Secrets = t.boolean("secrets", false)

		switch svc.Driver {
		case DriverProcess:
			svc.Run = t.str("run", "")
			if strings.TrimSpace(svc.Run) == "" {
				d.errorf(t.key("run"), "must not be empty")
			}
			svc.Cwd = t.str("cwd", "{{ worktree.path }}")
			svc.StopSignal = d.signal(t, "stop_signal")
			svc.StopTimeout = t.duration("stop_timeout", 10*time.Second)
		case DriverContainer:
			svc.Image = t.str("image", "")
			if strings.TrimSpace(svc.Image) == "" {
				d.errorf(t.key("image"), "must not be empty")
			}
			svc.Command = t.str("command", "")
			svc.PortMap = d.portMap(t)
			svc.Volumes = t.list("volumes")
			svc.CPUs = t.number("cpus")
			svc.Memory = t.str("memory", "")
		case DriverCompose:
			svc.ComposeService = t.str("compose", "")
			if strings.TrimSpace(svc.ComposeService) == "" {
				d.errorf(t.key("compose"), "must not be empty")
			}
			svc.PortMap = d.portMap(t)
		case DriverExternal:
			svc.URL = t.str("url", "")
			if strings.TrimSpace(svc.URL) == "" {
				d.errorf(t.key("url"), "must not be empty")
			}
		}
		// Keys of other drivers: a clear message instead of "unknown key".
		if svc.Driver != "" {
			own := driverKeys[svc.Driver]
			for _, drv := range []Driver{DriverProcess, DriverContainer, DriverCompose, DriverExternal} {
				for _, k := range driverKeys[drv] {
					if contains(own, k) || t.known[k] {
						continue
					}
					if t.has(k) {
						d.errorf(t.key(k), "only applies to %s services (set with %s), but %q is a %s service (set with %s)",
							drv, driverKey[drv], name, svc.Driver, driverKey[svc.Driver])
					}
				}
			}
		} else {
			for _, keys := range driverKeys {
				for _, k := range keys {
					t.declare(k)
				}
			}
		}
		t.finish()
		s.Services[name] = svc
	}
	return disabled
}

func (d *decoder) decodeReady(t *tbl) *Ready {
	r := &Ready{
		HTTP:     t.str("http", ""),
		TCP:      t.str("tcp", ""),
		Cmd:      t.str("cmd", ""),
		Log:      t.str("log", ""),
		Timeout:  t.duration("timeout", 60*time.Second),
		Interval: t.duration("interval", 500*time.Millisecond),
	}
	if r.HTTP == "" && r.TCP == "" && r.Cmd == "" && r.Log == "" {
		d.errorf(t.path, "needs at least one of http, tcp, cmd or log")
	}
	if r.Log != "" {
		if _, err := regexp.Compile(r.Log); err != nil {
			d.errorf(t.key("log"), "is not a valid regular expression: %v", err)
		}
	}
	t.finish()
	return r
}

func (d *decoder) signal(t *tbl, k string) string {
	raw := t.str(k, "SIGTERM")
	sig := strings.ToUpper(raw)
	if !strings.HasPrefix(sig, "SIG") {
		sig = "SIG" + sig
	}
	if !signals[sig] {
		names := make([]string, 0, len(signals))
		for n := range signals {
			names = append(names, n)
		}
		sort.Strings(names)
		d.errorf(t.key(k), "%q is not a supported signal; use one of %s", raw, strings.Join(names, ", "))
		return "SIGTERM"
	}
	return sig
}

func (d *decoder) portMap(t *tbl) map[int]string {
	out := map[int]string{}
	v, ok := t.declare("ports")
	if !ok {
		return out
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		d.errorf(t.key("ports"), `must map container ports to named ports, such as { 5432 = "pg" }`)
		return out
	}
	for k, e := range m {
		path := joinPath(t.key("ports"), k)
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 || n > 65535 {
			d.errorf(path, "%q is not a container port number", k)
			continue
		}
		name, isStr := e.(string)
		if !isStr {
			d.errorf(path, "must name a port from [ports], got %s", typeName(e))
			continue
		}
		out[n] = name
	}
	return out
}

func (d *decoder) checkEnvNames(path string, m map[string]string) {
	for k := range m {
		if !envVarRE.MatchString(k) {
			d.errorf(joinPath(path, k), "%q is not a valid environment variable name", k)
		}
	}
}

func (d *decoder) decodeCompose(t *tbl, s *Spec) {
	s.Compose = Compose{
		Files:   t.list("files"),
		Project: t.str("project", "{{ name }}-{{ env.slug }}"),
		Include: t.enum("include", "listed", "listed", "all"),
	}
	if !t.has("files") {
		s.Compose.Files = []string{"docker-compose.yml"}
	}
	t.finish()
}

// decodeData fills s.Data and returns the entry names in declaration order.
func (d *decoder) decodeData(dt *tbl, s *Spec) []string {
	names := dt.entries()
	for _, name := range names {
		path := dt.key(name)
		t := d.table(path, dt.m[name])
		if !identRE.MatchString(name) {
			d.errorf(path, "data name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		e := &Data{Name: name}
		if t.require("kind") {
			if v, _ := t.declare("kind"); v == "pg-database" {
				// Dropped on 2026-11-10: spwn assumes no particular database (design §10, decision 18).
				d.errorf(t.key("kind"), `"pg-database" was removed; run the database as an image or Compose service and give its data a kind = "dir" entry`)
			} else {
				e.Kind = DataKind(t.enum("kind", "", string(DataDir), string(DataSQLite)))
			}
		}
		if e.Kind == DataDir {
			t.require("service")
		}
		e.Service = t.str("service", "")
		e.Path = t.str("path", "{{ state.dir }}/data/"+name)
		e.Mount = t.str("mount", "")
		e.Source = t.str("source", "empty")
		if e.Source != "empty" && e.SourceSnapshot() == "" {
			d.errorf(t.key("source"), `must be "empty" or "snapshot:<name>", got %q`, e.Source)
		}
		e.Fork = t.enum("fork", "auto", "auto", "snapshot", "clone", "copy", "empty", "shared")
		e.Quiesce = t.enum("quiesce", "auto", "auto", "pause", "stop", "checkpoint", "none")
		e.URL = t.str("url", "")
		t.finish()
		s.Data[name] = e
	}
	return names
}

func (d *decoder) decodeSnapshots(st *tbl, s *Spec, dataOrder []string) {
	for _, name := range st.entries() {
		path := st.key(name)
		t := d.table(path, st.m[name])
		if !identRE.MatchString(name) {
			d.errorf(path, "snapshot name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		snap := &Snapshot{Name: name}
		snap.From = t.str("from", "empty")
		if t.has("data") {
			snap.Data = t.list("data")
		} else {
			snap.Data = append([]string(nil), dataOrder...)
		}
		if t.has("services") {
			snap.Services = t.list("services")
		} else {
			for _, n := range s.ServiceNames() {
				if s.Services[n].Stage == StageInfra {
					snap.Services = append(snap.Services, n)
				}
			}
		}
		snap.Steps = t.list("steps")
		if t.require("inputs") {
			snap.Inputs = t.list("inputs")
			if len(snap.Inputs) == 0 {
				d.errorf(t.key("inputs"), "must list at least one glob; it is the snapshot's cache key")
			}
		}
		snap.Keep = t.integer("keep", 3, 1, 1000)
		snap.Stale = t.enum("stale", "rebuild", "rebuild", "use")
		t.finish()
		s.Snapshots[name] = snap
	}
}

func (d *decoder) decodeFork(t *tbl, s *Spec) {
	s.Fork.Worktree = t.enum("worktree", "clone", "clone", "branch", "shared")
	s.Fork.Branch = t.str("branch", "spwn/{{ env.slug }}")
	s.Fork.RerunCreate = t.boolean("rerun_create", s.Fork.Worktree != "clone")
	t.finish()
}

func (d *decoder) decodeSecrets(t *tbl, s *Spec) {
	s.Secrets = Secrets{
		Provider: t.enum("provider", "env", "env", "dotenv", "1password", "doppler", "infisical", "vault", "cmd"),
		File:     t.str("file", ".env.secrets"),
		Run:      t.str("run", ""),
		Refs:     t.strMap("refs"),
		Generate: t.list("generate"),
		Required: t.boolean("required", true),
	}
	if s.Secrets.Provider == "cmd" && s.Secrets.Run == "" {
		d.errorAt("secrets.run", "secrets.provider", `is required when provider = "cmd"`)
	}
	for name := range s.Secrets.Refs {
		if !envVarRE.MatchString(name) {
			d.errorf(joinPath("secrets.refs", name), "%q is not a valid secret name; use letters, digits and _", name)
		}
	}
	seen := map[string]bool{}
	for i, name := range s.Secrets.Generate {
		p := elem("secrets.generate", i)
		switch {
		case !envVarRE.MatchString(name):
			d.errorAt("secrets.generate", p, "%q is not a valid secret name; use letters, digits and _", name)
		case s.Secrets.Refs[name] != "":
			d.errorAt("secrets.generate", p, "%q is also in refs; a secret is either resolved or generated", name)
		case seen[name]:
			d.errorAt("secrets.generate", p, "%q is listed twice", name)
		}
		seen[name] = true
	}
	t.finish()
}

func (d *decoder) decodeEnvFile(t *tbl, s *Spec) {
	s.EnvFile = EnvFile{
		Path:           t.str("path", ".spwn/env"),
		Format:         t.enum("format", "dotenv", "dotenv", "json"),
		Vars:           t.strMap("vars"),
		IncludeSecrets: t.boolean("include_secrets", false),
	}
	d.checkEnvNames("env_file.vars", s.EnvFile.Vars)
	t.finish()
}

func (d *decoder) decodeAgent(t *tbl, s *Spec) {
	a := Agent{
		MaxForks:    t.integer("max_forks", 4, 0, 1000),
		LogsTail:    t.integer("logs_tail", 200, 1, 1000000),
		ContextFile: t.str("context_file", ".spwn/AGENT.md"),
		IncludeIn:   t.list("include_in"),
		Notes:       t.str("notes", ""),
	}
	if t.has("tools") {
		a.Tools = t.list("tools")
		for i, tool := range a.Tools {
			if !contains(mcpTools, tool) {
				d.errorAt("agent.tools", elem("agent.tools", i), "unknown tool %q%s", tool, suggest(tool, mcpTools))
			}
		}
	} else {
		a.Tools = append([]string(nil), mcpTools[:len(mcpTools)-1]...)
	}
	if t.has("exec_services") {
		a.ExecServices = t.list("exec_services")
	} else {
		for _, n := range s.ServiceNames() {
			if s.Services[n].Driver != DriverExternal {
				a.ExecServices = append(a.ExecServices, n)
			}
		}
	}
	s.Agent = a
	t.finish()
}

func (d *decoder) decodeLimits(t *tbl, s *Spec) {
	s.Limits = Limits{
		MaxEnvs:  t.integer("max_envs", 8, 1, 10000),
		Active:   t.integer("active", 0, 0, 10000),
		LockIdle: t.duration("lock_idle", 30*time.Minute),
		Idle:     t.duration("idle", 4*time.Hour),
		TTL:      t.duration("ttl", 7*24*time.Hour),
		CPUs:     t.number("cpus"),
		Memory:   t.str("memory", ""),
	}
	t.finish()
}

// decodeProfiles checks only that each profile uses known top-level keys; merging is R22.
func (d *decoder) decodeProfiles(pt *tbl, s *Spec) {
	allowed := make([]string, 0, len(topLevelKeys))
	for _, k := range topLevelKeys {
		if k != "version" && k != "extends" && k != "profiles" {
			allowed = append(allowed, k)
		}
	}
	for _, name := range pt.entries() {
		path := pt.key(name)
		m, ok := pt.m[name].(map[string]any)
		if !ok {
			d.errorf(path, "must be a table, got %s", typeName(pt.m[name]))
			continue
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		d.sortByPosition(path, keys)
		for _, k := range keys {
			if !contains(allowed, k) {
				d.errorf(joinPath(path, k), "unknown key %q in profile %q%s", k, name, suggest(k, allowed))
			}
		}
		s.Profiles[name] = Profile{Name: name, Raw: m}
	}
}

func (d *decoder) decodeIntegrations(t *tbl, s *Spec) {
	s.Integrations = Integrations{
		ClaudeCode: t.boolean("claude_code", false),
		Herdr:      t.boolean("herdr", false),
		Cursor:     t.boolean("cursor", false),
	}
	t.finish()
}

func (d *decoder) decodeRemote(t *tbl, s *Spec) {
	s.Remote = Remote{
		Server:    t.str("server", ""),
		Placement: t.enum("placement", "", "local", "remote", "auto"),
		Pool:      t.integer("pool", 0, 0, 100000),
		Registry:  t.str("registry", ""),
	}
	t.finish()
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
