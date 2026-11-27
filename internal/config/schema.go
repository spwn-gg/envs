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
	"version", "name", "include", "shell", "services", "volumes", "secrets", "hooks", "env_file", "snapshots",
	"proxy", "fork", "agent", "limits", "integrations", "remote",
}

// mcpTools lists every MCP tool; env_destroy, off by default, stays last. env_lock and env_unlock are on by default
// and the server hides them while [limits].active is 0 (PRD 013).
var mcpTools = []string{"env_status", "env_logs", "env_exec", "env_reset", "env_snapshot", "env_fork", "env_lock",
	"env_unlock", "env_destroy"}

// Driver-specific service keys. ports and volumes belong to process and container services; post_start and
// pre_stop to container (and, with PRD 010, compose) services.
var driverKeys = map[Driver][]string{
	DriverProcess:   {"run", "working_dir", "stop_signal", "stop_grace_period", "ports", "volumes"},
	DriverContainer: {"image", "command", "cpus", "memory", "ports", "volumes", "post_start", "pre_stop"},
	DriverCompose:   {"ports", "volumes", "post_start", "pre_stop"},
	DriverExternal:  {"url"},
}

// driverKey is the key that selects each driver. Compose services have no key of their own: they come from an
// included Compose file (PRD 010).
var driverKey = map[Driver]string{DriverProcess: "run", DriverContainer: "image", DriverExternal: "url"}

// inferredDrivers lists the drivers a key in spwn.toml selects, in the order messages name them.
var inferredDrivers = []Driver{DriverProcess, DriverContainer, DriverExternal}

var signals = map[string]bool{"SIGHUP": true, "SIGINT": true, "SIGQUIT": true, "SIGKILL": true, "SIGUSR1": true, "SIGUSR2": true, "SIGTERM": true}

// refSchemes are the provider schemes a secret's ref may use (spec: the scheme picks the provider).
var refSchemes = []string{"op://", "doppler://", "infisical://", "vault://", "cmd:"}

// decodeSpec turns the decoded document into a Spec with defaults applied. It returns nil when the document cannot be
// read as spec version 1 at all.
func (d *decoder) decodeSpec(raw map[string]any, root string) *Spec {
	d.raw = raw
	top := d.table("", raw)
	s := &Spec{
		Root:      root,
		Hooks:     map[HookPoint][]Hook{},
		Services:  map[string]*Service{},
		Volumes:   map[string]*Volume{},
		Snapshots: map[string]*Snapshot{},
		Secrets:   map[string]*Secret{},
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
	top.declare("include") // consumed by the loader (merge.go); Load records the main file's list on the Spec
	s.Shell = strings.Fields(top.str("shell", "sh -c"))
	if len(s.Shell) == 0 {
		d.errorf("shell", "must not be empty")
		s.Shell = []string{"sh", "-c"}
	}

	d.legacyTopLevel(top, raw)
	d.decodeProxy(top.sub("proxy"), s)
	volumeOrder := d.decodeVolumes(top.sub("volumes"), s)
	d.decodeHooks(top.sub("hooks"), s)
	disabled, portDecls := d.decodeServices(top.sub("services"), s, &volumeOrder)
	portDecls = append(portDecls, d.decodeCompose(s)...)
	s.Profiles = profileNames(s)
	d.resolvePorts(portDecls, s)
	d.decodeSnapshots(top.sub("snapshots"), s, volumeOrder)
	d.decodeFork(top.sub("fork"), s)
	d.decodeSecrets(top.sub("secrets"), s)
	d.decodeEnvFile(top.sub("env_file"), s)
	d.decodeAgent(top.sub("agent"), s)
	d.decodeLimits(top.sub("limits"), s)
	d.decodeIntegrations(top.sub("integrations"), s)
	d.decodeRemote(top.sub("remote"), s)
	top.finish()

	d.validate(s, disabled)
	d.checkTemplates(s, raw)
	d.applyProfiles(s)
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

func (d *decoder) decodeProxy(t *tbl, s *Spec) {
	s.Proxy = Proxy{
		Enabled: t.boolean("enabled", true),
		Domain:  t.str("domain", "localhost"),
		Host:    t.str("host", "{{ route }}.{{ env.slug }}.{{ domain }}"),
		Listen:  t.integer("listen", 8642, 1, 65535),
	}
	t.finish()
}

// decodeVolumes fills s.Volumes from [volumes.<name>] tables and returns the names in declaration order. Owners
// come later, from the services' volumes entries.
func (d *decoder) decodeVolumes(vt *tbl, s *Spec) []string {
	names := vt.entries()
	for _, name := range names {
		path := vt.key(name)
		t := d.table(path, vt.m[name])
		if !identRE.MatchString(name) {
			d.errorf(path, "volume name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		v := defaultVolume(name)
		if val, ok := t.declare("kind"); ok && val == "pg-database" {
			// Dropped on 2026-11-10: spwn assumes no particular database (design §10, decision 18).
			d.errorf(t.key("kind"), `"pg-database" was removed; run the database as an image or Compose service and give its data a kind = "dir" volume`)
		} else {
			v.Kind = VolumeKind(t.enum("kind", string(VolumeDir), string(VolumeDir), string(VolumeSQLite)))
		}
		t.legacy("service", "is set by the service that mounts the volume: volumes = [%q] on that service", name+":<mount>")
		t.legacy("mount", "moved into the owning service's volumes entry: volumes = [%q]", name+":<mount>")
		v.Path = t.str("path", v.Path)
		v.Source = t.str("source", "empty")
		if v.Source != "empty" && v.SourceSnapshot() == "" {
			d.errorf(t.key("source"), `must be "empty" or "snapshot:<name>", got %q`, v.Source)
		}
		v.Fork = t.enum("fork", "auto", "auto", "snapshot", "clone", "copy", "empty", "shared")
		v.Quiesce = t.enum("quiesce", "auto", "auto", "pause", "stop", "checkpoint", "none")
		v.URL = t.str("url", "")
		t.finish()
		s.Volumes[name] = v
	}
	return names
}

// defaultVolume is a named volume with no [volumes.<name>] table (spec: every default).
func defaultVolume(name string) *Volume {
	return &Volume{Name: name, Kind: VolumeDir, Path: "{{ state.dir }}/data/" + name, Source: "empty", Fork: "auto", Quiesce: "auto"}
}

// decodeHooks fills s.Hooks.
func (d *decoder) decodeHooks(ht *tbl, s *Spec) {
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
			if d.setInMain(path) {
				d.warnf(path, "hooks.%s = false only makes sense in %s; these hooks are disabled", point, LocalFileName)
			}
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
			if t.has("depends_on") {
				switch h.Point {
				case HookProvision:
					h.DependsOn = t.list("depends_on")
				case HookCreate:
					d.errorf(t.key("depends_on"), "create hooks run before any service starts; move the hook to provision to depend on a service")
				default:
					d.errorf(t.key("depends_on"), "only applies to provision hooks; %s hooks run when every service is already up (or down)", point)
				}
			}
			h.WorkingDir = t.str("working_dir", "{{ worktree.path }}")
			h.Environment = t.strMap("environment")
			d.checkEnvNames(t.key("environment"), h.Environment)
			h.Inputs = t.list("inputs")
			h.Timeout = t.duration("timeout", 10*time.Minute)
			h.OnFail = OnFail(t.enum("on_fail", string(OnFailAbort), string(OnFailAbort), string(OnFailWarn)))
			h.Secrets = d.secretList(t)
			t.legacy("in", "was removed; a command inside a container is [[services.%s.post_start]] (or pre_stop for teardown)", stringOr(t.m["in"], "<svc>"))
			t.legacy("cwd", "is now working_dir")
			t.legacy("env", "is now environment")
			t.finish()
			s.Hooks[h.Point] = append(s.Hooks[h.Point], h)
		}
	}
}

// secretList reads a secrets key as a list of names, turning the earlier shape's boolean into a legacy diagnostic.
func (d *decoder) secretList(t *tbl) []string {
	if v, ok := t.m["secrets"]; ok {
		if _, isBool := v.(bool); isBool {
			t.legacy("secrets", `is now a list of secret names: secrets = ["NAME"]`)
			return nil
		}
	}
	return t.list("secrets")
}

// defaultHookName is the first line of run, cut to 40 characters.
func defaultHookName(run string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(run), "\n", 2)[0])
	if r := []rune(line); len(r) > 40 {
		return string(r[:40])
	}
	return line
}

// portDecl is one port as declared, before offsets are resolved across the file.
type portDecl struct {
	Port
	path     string // the element's key path, for diagnostics
	explicit bool   // offset was set
	// auto marks a port named after a Compose service's published port, with no ports entry of its own (PRD 010).
	auto bool
}

// decodeServices fills s.Services, the owners of s.Volumes (adding volumes no table declares, appended to
// volumeOrder) and returns the names of services disabled with false plus every port declared, in file order.
func (d *decoder) decodeServices(st *tbl, s *Spec, volumeOrder *[]string) (map[string]bool, []portDecl) {
	disabled := map[string]bool{}
	var ports []portDecl
	for _, name := range st.entries() {
		path := st.key(name)
		v := st.m[name]
		if b, ok := v.(bool); ok {
			if b {
				d.errorf(path, "must be a table or false")
			} else {
				if d.setInMain(path) {
					d.warnf(path, "services.%s = false only makes sense in %s; the service is disabled", name, LocalFileName)
				}
				disabled[name] = true
			}
			continue
		}
		if !identRE.MatchString(name) {
			d.errorf(path, "service name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		t := d.table(path, v)
		svc := &Service{Name: name, Environment: map[string]string{}, PortMap: map[int]string{}}

		var present []Driver
		for _, drv := range inferredDrivers {
			if t.has(driverKey[drv]) {
				present = append(present, drv)
			}
		}
		composeService := d.compose != nil && d.compose.HasService(name)
		switch len(present) {
		case 1:
			svc.Driver = present[0]
			if composeService {
				d.errorf(path, "%q is a service of %s; a [services.%s] table configures that service and cannot set %s (rename one of them)",
					name, d.describeCompose(), name, driverKey[svc.Driver])
			}
		case 0:
			switch {
			case composeService:
				svc.Driver = DriverCompose
				svc.Restart = RestartOnFailure
			case d.compose != nil && len(d.compose.DisabledBy(name)) > 0:
				d.errorf(path, "Compose service %q is only active with profile %s; profiles on Compose services are not supported yet", name,
					strings.Join(d.compose.DisabledBy(name), ", "))
			default:
				if _, legacyCompose := t.m["compose"]; !legacyCompose {
					d.errorf(path, "needs exactly one of run, image or url%s", d.composeServiceNote(name))
				}
			}
		default:
			keys := make([]string, len(present))
			for i, drv := range present {
				keys[i] = driverKey[drv]
			}
			d.errorf(path, "sets %s; a service needs exactly one of run, image or url", strings.Join(keys, " and "))
		}

		svc.DependsOn = t.list("depends_on")
		if t.has("healthcheck") {
			svc.Healthcheck = d.decodeHealthcheck(t.sub("healthcheck"))
		}
		svc.Environment = t.strMap("environment")
		d.checkEnvNames(t.key("environment"), svc.Environment)
		svc.Restart = Restart(t.enum("restart", string(RestartOnFailure), string(RestartNo), string(RestartOnFailure)))
		svc.Secrets = d.secretList(t)
		svc.Profiles = t.list("profiles")
		for i, p := range svc.Profiles {
			if !identRE.MatchString(p) {
				d.errorAt(t.key("profiles"), elem(t.key("profiles"), i), "profile name %q must start with a letter or _ and use letters, digits, _ or -", p)
			}
		}

		switch svc.Driver {
		case DriverProcess:
			svc.Run = t.str("run", "")
			if strings.TrimSpace(svc.Run) == "" {
				d.errorf(t.key("run"), "must not be empty")
			}
			svc.WorkingDir = t.str("working_dir", "{{ worktree.path }}")
			svc.StopSignal = d.signal(t, "stop_signal")
			svc.StopGracePeriod = t.duration("stop_grace_period", 10*time.Second)
		case DriverContainer:
			svc.Image = t.str("image", "")
			if strings.TrimSpace(svc.Image) == "" {
				d.errorf(t.key("image"), "must not be empty")
			}
			svc.Command = t.str("command", "")
			svc.CPUs = t.number("cpus")
			svc.Memory = t.str("memory", "")
			svc.PostStart = d.decodeServiceHooks(t, svc, PostStart)
			svc.PreStop = d.decodeServiceHooks(t, svc, PreStop)
		case DriverCompose:
			svc.PostStart = d.decodeServiceHooks(t, svc, PostStart)
			svc.PreStop = d.decodeServiceHooks(t, svc, PreStop)
		case DriverExternal:
			svc.URL = t.str("url", "")
			if strings.TrimSpace(svc.URL) == "" {
				d.errorf(t.key("url"), "must not be empty")
			}
		}
		if svc.Driver == DriverProcess || svc.Driver == DriverContainer || svc.Driver == DriverCompose {
			ports = append(ports, d.decodePorts(t, svc)...)
			d.decodeMounts(t, svc, s, volumeOrder)
		}
		// Keys of other drivers: a clear message instead of "unknown key".
		if svc.Driver != "" {
			own := driverKeys[svc.Driver]
			for _, drv := range inferredDrivers {
				for _, k := range driverKeys[drv] {
					if contains(own, k) || t.known[k] || !t.has(k) {
						continue
					}
					switch {
					case (k == "post_start" || k == "pre_stop") && svc.Driver == DriverProcess:
						d.errorf(t.key(k), "runs inside a container; %q is a host process, so use a provision hook with depends_on = [%q] instead", name, name)
					case (k == "post_start" || k == "pre_stop") && svc.Driver == DriverExternal:
						d.errorf(t.key(k), "runs inside a container; %q is an external service spwn does not start", name)
					case (k == "ports" || k == "volumes") && svc.Driver == DriverExternal:
						d.errorf(t.key(k), "does not apply to external services; spwn only templates their url")
					case svc.Driver == DriverCompose:
						d.errorf(t.key(k), "only applies to %s services (set with %s), but %q is a service of %s, which defines it",
							drv, driverKey[drv], name, d.describeCompose())
					default:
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
		d.legacyServiceKeys(t)
		t.finish()
		s.Services[name] = svc
	}
	return disabled, ports
}

// profileNames collects the profile names the services declare, sorted.
func profileNames(s *Spec) []string {
	seen := map[string]bool{}
	var out []string
	for _, svc := range s.Services {
		for _, p := range svc.Profiles {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// decodePorts reads a service's ports array: short strings "name[:target][/protocol]" or tables.
func (d *decoder) decodePorts(t *tbl, svc *Service) []portDecl {
	v, ok := t.declare("ports")
	if !ok {
		return nil
	}
	key := t.key("ports")
	arr, isArr := v.([]any)
	if !isArr {
		if m, isMap := v.(map[string]any); isMap {
			// The earlier shape: ports = { 5432 = "pg" }.
			msg := `is now an array: ports = ["<name>:<target>"]`
			for _, k := range sortedKeys(m) {
				if n, isStr := m[k].(string); isStr {
					msg = "is now an array: ports = [" + strconv.Quote(n+":"+k) + "]"
					break
				}
			}
			d.errorf(key, "%s", msg)
			return nil
		}
		d.errorf(key, `must be an array of ports such as ["pg:5432/tcp"] or [{ name = "web", env = "PORT" }], got %s`, typeName(v))
		return nil
	}
	var out []portDecl
	for i, e := range arr {
		ep := elem(key, i)
		p := portDecl{path: ep}
		p.Service = svc.Name
		p.Protocol = ProtocolHTTP
		switch x := e.(type) {
		case string:
			if !d.parseShortPort(ep, x, &p) {
				continue
			}
			p.Env = defaultPortEnv(p.Name)
		case map[string]any:
			pt := d.table(ep, x)
			hasName := pt.require("name")
			p.Name = pt.str("name", "")
			if pt.has("target") {
				p.Target = pt.integer("target", 0, 1, 65535)
			}
			p.Protocol = Protocol(pt.enum("protocol", "http", "http", "tcp"))
			p.Env = pt.str("env", defaultPortEnv(p.Name))
			if pt.has("offset") {
				p.Offset = pt.integer("offset", -1, 0, 65535)
				p.explicit = p.Offset >= 0
			}
			if p.Protocol == ProtocolHTTP {
				p.Route = p.Name
			}
			if pv, ok := pt.declare("proxy"); ok {
				switch r := pv.(type) {
				case bool:
					if r {
						d.errorf(pt.key("proxy"), "must be a route name or false")
					} else {
						p.Route = ""
					}
				case string:
					if p.Protocol == ProtocolTCP {
						d.errorf(pt.key("proxy"), "only http ports get a proxy route; remove proxy or set protocol = \"http\"")
					} else {
						p.Route = r
					}
				default:
					d.errorf(pt.key("proxy"), "must be a route name or false, got %s", typeName(pv))
				}
			}
			pt.finish()
			if !hasName {
				continue
			}
		default:
			d.errorAt(key, ep, "element %d must be a port string such as %q or a table with name, got %s", i, "pg:5432/tcp", typeName(e))
			continue
		}
		if !identRE.MatchString(p.Name) {
			d.errorAt(key, ep, "port name %q must start with a letter or _ and use letters, digits, _ or -", p.Name)
			continue
		}
		switch {
		case svc.Driver == DriverCompose && p.Target == 0:
			d.errorAt(key, ep, "port %q needs the container port it names: write %q so spwn knows which published port of Compose service %q it is", p.Name, p.Name+":<target>", svc.Name)
		case svc.Driver == DriverContainer && p.Target == 0:
			d.errorAt(key, ep, "port %q needs a container port: write %q (or set target) so spwn knows what to publish", p.Name, p.Name+":<target>")
		case svc.Driver == DriverProcess && p.Target != 0:
			d.errorAt(key, ep, "port %q has a container port, but %q is a host process that reads $%s; write %q", p.Name, svc.Name, p.Env, p.Name)
		}
		if p.Target != 0 {
			if other, dup := svc.PortMap[p.Target]; dup {
				d.errorAt(key, ep, "container port %d is already published as %q", p.Target, other)
			}
			svc.PortMap[p.Target] = p.Name
		}
		out = append(out, p)
	}
	return out
}

// parseShortPort reads "name[:target][/protocol]" into p and reports whether it is well-formed.
func (d *decoder) parseShortPort(path, s string, p *portDecl) bool {
	rest := s
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		proto := rest[i+1:]
		rest = rest[:i]
		switch proto {
		case "http", "tcp":
			p.Protocol = Protocol(proto)
		default:
			d.errorf(path, "protocol %q in %q must be http or tcp", proto, s)
			return false
		}
	}
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		target := rest[i+1:]
		rest = rest[:i]
		n, err := strconv.Atoi(target)
		if err != nil || n < 1 || n > 65535 {
			d.errorf(path, "container port %q in %q is not a port number", target, s)
			return false
		}
		p.Target = n
	}
	p.Name = rest
	if p.Protocol == ProtocolHTTP {
		p.Route = rest
	}
	return true
}

// resolvePorts assigns offsets across the whole file and checks names, env names and routes are unique.
func (d *decoder) resolvePorts(decls []portDecl, s *Spec) {
	block := (len(decls) + 9) / 10 * 10
	used := map[int]string{}
	names := map[string]string{} // port name -> owning service
	for i := range decls {
		p := &decls[i]
		if other, dup := names[p.Name]; dup {
			switch {
			case p.auto:
				d.errorf(p.path, "Compose service %q publishes port %d, which spwn names %q, but service %q already declares a port of that name; name it with ports = [%q] on [services.%s]",
					p.Service, p.Target, p.Name, other, "<name>:"+strconv.Itoa(p.Target), p.Service)
			default:
				d.errorf(p.path, "port %q is already declared by service %q; port names are unique across the file", p.Name, other)
			}
			continue
		}
		names[p.Name] = p.Service
		if !p.explicit {
			continue
		}
		switch {
		case p.Offset >= block:
			d.errorf(joinPath(p.path, "offset"), "offset %d is outside the port block; with %d ports the block has offsets 0-%d", p.Offset, len(decls), block-1)
		case used[p.Offset] != "":
			d.errorf(joinPath(p.path, "offset"), "offset %d is already used by port %q", p.Offset, used[p.Offset])
		default:
			used[p.Offset] = p.Name
		}
	}
	next := 0
	envs := map[string]string{}
	routes := map[string]string{}
	seen := map[string]bool{}
	for i := range decls {
		p := &decls[i]
		if seen[p.Name] {
			continue // a duplicate, reported above
		}
		seen[p.Name] = true
		if !p.explicit {
			for used[next] != "" {
				next++
			}
			p.Offset = next
			used[next] = p.Name
		}
		if !envVarRE.MatchString(p.Env) {
			d.errorf(joinPath(p.path, "env"), "%q is not a valid environment variable name", p.Env)
		} else if other := envs[p.Env]; other != "" {
			d.errorf(joinPath(p.path, "env"), "%q is already used by port %q", p.Env, other)
		} else {
			envs[p.Env] = p.Name
		}
		if p.Route != "" {
			if !labelRE.MatchString(p.Route) {
				d.errorf(p.path, "route %q is not a valid hostname label; set proxy to a name such as \"api\", or to false", p.Route)
			} else if other := routes[p.Route]; other != "" {
				d.errorf(p.path, "route %q is already used by port %q", p.Route, other)
			} else {
				routes[p.Route] = p.Name
			}
		}
		s.Ports = append(s.Ports, p.Port)
	}
}

// decodeMounts reads a service's volumes array: named volumes ("name[:path[:ro]]") become owned entries of
// s.Volumes, bind mounts ("./x:/y[:ro]") stay on the service for the driver.
func (d *decoder) decodeMounts(t *tbl, svc *Service, s *Spec, volumeOrder *[]string) {
	v, ok := t.declare("volumes")
	if !ok {
		return
	}
	key := t.key("volumes")
	arr, isArr := v.([]any)
	if !isArr {
		d.errorf(key, `must be an array of mounts such as ["pgdata:/var/lib/postgresql/data"], got %s`, typeName(v))
		return
	}
	for i, e := range arr {
		ep := elem(key, i)
		str, isStr := e.(string)
		if !isStr {
			d.errorAt(key, ep, "element %d must be a mount string such as %q, got %s", i, "pgdata:/var/lib/postgresql/data", typeName(e))
			continue
		}
		parts := strings.Split(str, ":")
		src := parts[0]
		if strings.HasPrefix(src, "/") || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") {
			if svc.Driver == DriverCompose {
				d.errorAt(key, ep, "bind mount %q belongs in the Compose file that defines %q; here volumes names spwn volumes to fork", str, svc.Name)
				continue
			}
			if svc.Driver != DriverContainer {
				d.errorAt(key, ep, "bind mount %q only applies to container services; a host process reads the path directly", str)
				continue
			}
			if len(parts) < 2 || parts[1] == "" {
				d.errorAt(key, ep, "bind mount %q needs a container path: %q", str, src+":<path>")
				continue
			}
			svc.Volumes = append(svc.Volumes, str)
			continue
		}
		if !identRE.MatchString(src) {
			d.errorAt(key, ep, "volume name %q must start with a letter or _ and use letters, digits, _ or -", src)
			continue
		}
		mount, ro := "", false
		switch len(parts) {
		case 1:
		case 2, 3:
			mount = parts[1]
			if len(parts) == 3 {
				switch parts[2] {
				case "ro":
					ro = true
				case "rw":
				default:
					d.errorAt(key, ep, "%q: the mount option must be ro or rw, got %q", str, parts[2])
					continue
				}
			}
		default:
			d.errorAt(key, ep, "%q is not a mount; write %q", str, src+":<path>[:ro]")
			continue
		}
		inContainer := svc.Driver == DriverContainer || svc.Driver == DriverCompose
		switch {
		case inContainer && mount == "":
			d.errorAt(key, ep, "volume %q needs the path it is mounted at inside the container: %q", src, src+":<path>")
			continue
		case inContainer && !strings.HasPrefix(mount, "/"):
			d.errorAt(key, ep, "mount path %q for volume %q must be absolute inside the container", mount, src)
			continue
		case svc.Driver == DriverProcess && mount != "":
			d.errorAt(key, ep, "volume %q has a mount path, but %q is a host process; write %q and read {{ volumes.%s.path }}", src, svc.Name, src, src)
			continue
		}
		vol, declared := s.Volumes[src]
		if !declared {
			vol = defaultVolume(src)
			s.Volumes[src] = vol
			*volumeOrder = append(*volumeOrder, src)
		}
		if vol.Service != "" {
			d.errorAt(key, ep, "volume %q is already mounted by service %q; a volume has one owner", src, vol.Service)
			continue
		}
		vol.Service, vol.Mount, vol.ReadOnly = svc.Name, mount, ro
	}
}

// decodeServiceHooks reads [[services.<name>.post_start]] or pre_stop.
func (d *decoder) decodeServiceHooks(t *tbl, svc *Service, kind ServiceHookKind) []ServiceHook {
	v, ok := t.declare(string(kind))
	if !ok {
		return nil
	}
	key := t.key(string(kind))
	arr, isArr := v.([]any)
	if !isArr {
		d.errorf(key, "must be an array of tables written [[services.%s.%s]], got %s", svc.Name, kind, typeName(v))
		return nil
	}
	var out []ServiceHook
	for i, e := range arr {
		hp := elem(key, i)
		ht := d.table(hp, e)
		h := ServiceHook{Service: svc.Name, Kind: kind}
		if ht.require("command") {
			h.Command = ht.str("command", "")
			if strings.TrimSpace(h.Command) == "" {
				d.errorf(ht.key("command"), "must not be empty")
			}
		}
		ht.legacy("run", "is now command: a %s entry runs inside the container", kind)
		h.Name = ht.str("name", defaultHookName(h.Command))
		h.Environment = ht.strMap("environment")
		d.checkEnvNames(ht.key("environment"), h.Environment)
		h.Inputs = ht.list("inputs")
		h.Timeout = ht.duration("timeout", 10*time.Minute)
		h.OnFail = OnFail(ht.enum("on_fail", string(OnFailAbort), string(OnFailAbort), string(OnFailWarn)))
		h.Secrets = d.secretList(ht)
		ht.finish()
		out = append(out, h)
	}
	return out
}

func (d *decoder) decodeHealthcheck(t *tbl) *Healthcheck {
	r := &Healthcheck{
		HTTP:     t.str("http", ""),
		TCP:      t.str("tcp", ""),
		Cmd:      t.str("cmd", ""),
		Log:      t.str("log", ""),
		Timeout:  t.duration("timeout", 60*time.Second),
		Interval: t.duration("interval", 500*time.Millisecond),
	}
	if t.has("test") {
		// Compose's name for the command check.
		if r.Cmd != "" {
			d.errorf(t.key("test"), "is an alias of cmd; set one of them")
		} else {
			r.Cmd = t.str("test", "")
		}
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

func (d *decoder) checkEnvNames(path string, m map[string]string) {
	for k := range m {
		if !envVarRE.MatchString(k) {
			d.errorf(joinPath(path, k), "%q is not a valid environment variable name", k)
		}
	}
}

func (d *decoder) decodeSnapshots(st *tbl, s *Spec, volumeOrder []string) {
	for _, name := range st.entries() {
		path := st.key(name)
		t := d.table(path, st.m[name])
		if !identRE.MatchString(name) {
			d.errorf(path, "snapshot name %q must start with a letter or _ and use letters, digits, _ or -", name)
		}
		snap := &Snapshot{Name: name}
		snap.From = t.str("from", "empty")
		t.legacy("data", "is now volumes")
		if t.has("volumes") {
			snap.Volumes = t.list("volumes")
			d.explicit[path+".volumes"] = true
		} else {
			snap.Volumes = append([]string(nil), volumeOrder...)
		}
		if t.has("services") {
			snap.Services = t.list("services")
			d.explicit[path+".services"] = true
		} else {
			snap.Services = snapshotServices(s, snap.Volumes)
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

// snapshotServices is a snapshot's default services: the owners of the captured volumes and, transitively, the
// services they depend on (FR-12).
func snapshotServices(s *Spec, volumes []string) []string {
	want := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		svc, ok := s.Services[name]
		if !ok || want[name] {
			return
		}
		want[name] = true
		for _, dep := range svc.DependsOn {
			visit(dep)
		}
	}
	for _, n := range volumes {
		if v := s.Volumes[n]; v != nil && v.Service != "" {
			visit(v.Service)
		}
	}
	return sortedKeys(want)
}

func (d *decoder) decodeFork(t *tbl, s *Spec) {
	s.Fork.Worktree = t.enum("worktree", "clone", "clone", "branch", "shared")
	s.Fork.Branch = t.str("branch", "spwn/{{ env.slug }}")
	s.Fork.RerunCreate = t.boolean("rerun_create", s.Fork.Worktree != "clone")
	t.finish()
}

// legacySecretsKeys are the keys of the earlier single [secrets] table.
var legacySecretsKeys = []string{"provider", "refs", "generate", "file", "run", "required"}

// decodeSecrets reads one [secrets.<NAME>] table per secret.
func (d *decoder) decodeSecrets(st *tbl, s *Spec) {
	for _, name := range st.entries() {
		path := st.key(name)
		v := st.m[name]
		if contains(legacySecretsKeys, name) {
			d.errorf(path, "is now one table per secret: [secrets.NAME] with environment, file, ref or generate")
			continue
		}
		t := d.table(path, v)
		if !envVarRE.MatchString(name) {
			d.errorf(path, "secret name %q must be an environment variable name: letters, digits and _", name)
		}
		sec := &Secret{Name: name, Required: true}
		var sources []string
		if t.has("environment") {
			sec.Environment = t.str("environment", "")
			if sec.Environment == "" || !envVarRE.MatchString(sec.Environment) {
				d.errorf(t.key("environment"), "%q is not a valid environment variable name", sec.Environment)
			}
			sources = append(sources, "environment")
		}
		if t.has("file") {
			sec.File = t.str("file", "")
			if strings.TrimSpace(sec.File) == "" {
				d.errorf(t.key("file"), "must not be empty")
			}
			sources = append(sources, "file")
		}
		if t.has("ref") {
			sec.Ref = t.str("ref", "")
			if !hasRefScheme(sec.Ref) {
				d.errorf(t.key("ref"), "%q must start with one of %s; the scheme picks the provider", sec.Ref, strings.Join(refSchemes, ", "))
			}
			sources = append(sources, "ref")
		}
		if t.boolean("generate", false) {
			sec.Generate = true
			sources = append(sources, "generate")
		}
		sec.Required = t.boolean("required", true)
		if len(sources) > 1 {
			d.errorf(path, "sets %s; a secret has exactly one source", strings.Join(sources, " and "))
		}
		if len(sources) == 0 {
			sec.Environment = name
		}
		t.finish()
		s.Secrets[name] = sec
	}
}

func hasRefScheme(ref string) bool {
	for _, p := range refSchemes {
		if strings.HasPrefix(ref, p) && len(ref) > len(p) {
			return true
		}
	}
	return false
}

func (d *decoder) decodeEnvFile(t *tbl, s *Spec) {
	s.EnvFile = EnvFile{
		Path:        t.str("path", ".spwn/env"),
		Format:      t.enum("format", "dotenv", "dotenv", "json"),
		Environment: t.strMap("environment"),
	}
	s.EnvFile.Secrets = d.secretList(t)
	// The file is written into the worktree (PRD 016 FR-2): no absolute paths, nothing that climbs out of it.
	switch p := s.EnvFile.Path; {
	case p == "":
		d.errorf(t.key("path"), "must not be empty")
	case filepath.IsAbs(p):
		d.errorf(t.key("path"), "must be relative to the worktree, got an absolute path")
	case filepath.Clean(p) == "." || filepath.Clean(p) == ".." || strings.HasPrefix(filepath.Clean(p), "../"):
		d.errorf(t.key("path"), "must stay inside the worktree")
	}
	d.checkEnvNames("env_file.environment", s.EnvFile.Environment)
	t.legacy("vars", "is now environment")
	t.legacy("include_secrets", `is now a list: secrets = ["NAME"]`)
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
		d.explicit["agent.exec_services"] = true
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

// stringOr returns v when it is a string, else def.
func stringOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}
