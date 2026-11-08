package config

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/spwn-gg/envs/internal/template"
)

// validate runs the cross-reference and graph checks (FR-8, FR-9) on a decoded spec.
func (d *decoder) validate(s *Spec, disabled map[string]bool) {
	services := s.ServiceNames()
	refService := func(key, posPath, name string) bool {
		if s.Services[name] != nil {
			return true
		}
		if disabled[name] {
			d.errorAt(key, posPath, "service %q is disabled", name)
		} else {
			d.errorAt(key, posPath, "unknown service %q%s", name, suggest(name, services))
		}
		return false
	}
	portNames := make([]string, len(s.Ports))
	hasHTTPPort := false
	for i, p := range s.Ports {
		portNames[i] = p.Name
		hasHTTPPort = hasHTTPPort || p.Protocol == ProtocolHTTP
	}
	refPort := func(key, posPath, name string) {
		if _, ok := s.Port(name); !ok {
			d.errorAt(key, posPath, "unknown port %q%s", name, suggest(name, portNames))
		}
	}
	dataNames := sortedKeys(s.Data)
	refData := func(key, posPath, name string) {
		if s.Data[name] == nil {
			d.errorAt(key, posPath, "unknown data entry %q%s", name, suggest(name, dataNames))
		}
	}
	snapNames := sortedKeys(s.Snapshots)
	refSnapshot := func(key, posPath, name string) {
		if s.Snapshots[name] == nil {
			d.errorAt(key, posPath, "unknown snapshot %q%s", name, suggest(name, snapNames))
		}
	}

	for _, name := range services {
		svc := s.Services[name]
		path := "services." + name
		dep := joinPath(path, "depends_on")
		for i, other := range svc.DependsOn {
			if other == name {
				d.errorAt(dep, elem(dep, i), "a service cannot depend on itself")
				continue
			}
			if refService(dep, elem(dep, i), other) && svc.Stage == StageInfra && s.Services[other].Stage == StageApp {
				d.errorAt(dep, elem(dep, i), "infra service %q cannot depend on app service %q; infra starts first", name, other)
			}
		}
		for _, cport := range sortedInts(svc.PortMap) {
			k := joinPath(joinPath(path, "ports"), strconv.Itoa(cport))
			refPort(k, k, svc.PortMap[cport])
		}
		if r := svc.Ready; r != nil {
			if r.TCP != "" {
				refPort(joinPath(path, "ready.tcp"), joinPath(path, "ready.tcp"), r.TCP)
			}
			if strings.HasPrefix(r.HTTP, "/") && !hasHTTPPort {
				d.errorf(joinPath(path, "ready.http"), "a path needs an http port in [ports]; use a full URL or declare one")
			}
		}
		if svc.Data != "" {
			refData(joinPath(path, "data"), joinPath(path, "data"), svc.Data)
		}
	}

	for _, name := range dataNames {
		e := s.Data[name]
		path := "data." + name
		if e.Service != "" {
			refService(joinPath(path, "service"), joinPath(path, "service"), e.Service)
		}
		// A container service sees its data only through a bind mount (PRD 006 FR-3).
		if e.Kind == DataDir && e.Mount == "" {
			for _, svcName := range sortedKeys(s.Services) {
				svc := s.Services[svcName]
				if (svc.Data == name || e.Service == svcName) && (svc.Driver == DriverContainer || svc.Driver == DriverCompose) {
					d.errorf(path, "is used by %s service %q, which sees it only through a mount; set mount to the path inside the container",
						svc.Driver, svcName)
					break
				}
			}
		}
		if snap := e.SourceSnapshot(); snap != "" {
			refSnapshot(joinPath(path, "source"), joinPath(path, "source"), snap)
		}
	}

	for _, name := range snapNames {
		snap := s.Snapshots[name]
		path := "snapshots." + name
		if snap.From != "empty" {
			refSnapshot(joinPath(path, "from"), joinPath(path, "from"), snap.From)
		}
		for i, n := range snap.Data {
			refData(joinPath(path, "data"), elem(joinPath(path, "data"), i), n)
		}
		for i, n := range snap.Services {
			refService(joinPath(path, "services"), elem(joinPath(path, "services"), i), n)
		}
	}

	for _, point := range HookPoints {
		for i, h := range s.Hooks[point] {
			if h.In == "" {
				continue
			}
			k := joinPath(elem("hooks."+string(point), i), "in")
			if point == HookCreate {
				// create hooks run before any service starts, so there is no container to run in (PRD 006 FR-11).
				d.errorf(k, "create hooks run before services start; use provision or a later hook point to run inside %q", h.In)
				continue
			}
			if refService(k, k, h.In) {
				if drv := s.Services[h.In].Driver; drv != DriverContainer && drv != DriverCompose {
					d.errorf(k, "service %q is a %s service; in needs a container or compose service", h.In, drv)
				}
			}
		}
	}

	for i, n := range s.Agent.ExecServices {
		refService("agent.exec_services", elem("agent.exec_services", i), n)
	}

	points := make([]string, len(HookPoints))
	for i, p := range HookPoints {
		points[i] = string(p)
	}
	for _, name := range sortedKeys(s.Profiles) {
		path := "profiles." + name
		raw := s.Profiles[name].Raw
		if m, ok := raw["services"].(map[string]any); ok {
			for _, svc := range sortedKeys(m) {
				k := joinPath(joinPath(path, "services"), svc)
				if s.Services[svc] == nil && !disabled[svc] {
					d.errorf(k, "unknown service %q%s", svc, suggest(svc, services))
				}
			}
		}
		if m, ok := raw["hooks"].(map[string]any); ok {
			for _, p := range sortedKeys(m) {
				if !contains(points, p) {
					d.errorf(joinPath(joinPath(path, "hooks"), p), "unknown hook point %q%s", p, suggest(p, points))
				}
			}
		}
	}

	d.checkDependsOnCycles(s)
	d.checkSnapshotCycles(s)
}

func (d *decoder) checkDependsOnCycles(s *Spec) {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	reported := map[string]bool{}
	var stack []string
	var visit func(name string)
	visit = func(name string) {
		state[name] = visiting
		stack = append(stack, name)
		for _, dep := range s.Services[name].DependsOn {
			if s.Services[dep] == nil || dep == name {
				continue
			}
			switch state[dep] {
			case visiting:
				i := indexOf(stack, dep)
				cycle := append(append([]string(nil), stack[i:]...), dep)
				members := append([]string(nil), stack[i:]...)
				sort.Strings(members)
				if key := strings.Join(members, ","); !reported[key] {
					reported[key] = true
					d.errorf("services."+cycle[0]+".depends_on", "depends_on cycle: %s", strings.Join(cycle, " -> "))
				}
			case unvisited:
				visit(dep)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
	}
	for _, name := range s.ServiceNames() {
		if state[name] == unvisited {
			visit(name)
		}
	}
}

func (d *decoder) checkSnapshotCycles(s *Spec) {
	reported := map[string]bool{}
	for _, name := range sortedKeys(s.Snapshots) {
		seen := map[string]bool{name: true}
		chain := []string{name}
		for cur := s.Snapshots[name].From; cur != "empty" && s.Snapshots[cur] != nil; cur = s.Snapshots[cur].From {
			chain = append(chain, cur)
			if seen[cur] {
				members := append([]string(nil), chain[indexOf(chain, cur):len(chain)-1]...)
				sort.Strings(members)
				if key := strings.Join(members, ","); !reported[key] {
					reported[key] = true
					d.errorf("snapshots."+cur+".from", "from cycle: %s", strings.Join(chain[indexOf(chain, cur):], " -> "))
				}
				break
			}
			seen[cur] = true
		}
	}
}

// templateScope says which names a string may use besides the static ones.
type templateScope struct {
	// secrets is "" when secrets are allowed, otherwise the message explaining why not.
	secrets string
	extras  map[string]bool
}

// contextOnly are names that exist only inside one key.
var contextOnly = map[string]string{"route": "proxy.host", "domain": "proxy.host", "ref": "secrets.run", "name": "compose.project"}

const secretsElsewhere = "secrets are only available in services and hooks with secrets = true, or in [env_file] vars with include_secrets = true"

// checkTemplates validates every {{ name }} in every string of the document against the spec (FR-10).
func (d *decoder) checkTemplates(s *Spec, raw map[string]any, hookSecrets map[string]bool) {
	known := map[string]bool{
		"env.id": true, "env.slug": true, "env.parent": true, "worktree.path": true,
		"git.branch": true, "git.sha": true, "state.dir": true,
	}
	for _, p := range s.Ports {
		known["ports."+p.Name] = true
		if p.Route != "" {
			known["proxy."+p.Route+".url"] = true
		}
	}
	for name := range s.Services {
		known["services."+name+".host"] = true
	}
	for name, e := range s.Data {
		if e.Kind == DataDir || e.Kind == DataSQLite {
			known["data."+name+".path"] = true
		}
		if e.URL != "" {
			known["data."+name+".url"] = true
		}
	}
	secretNames := map[string]bool{}
	for n := range s.Secrets.Refs {
		secretNames[n] = true
	}
	for _, n := range s.Secrets.Generate {
		secretNames[n] = true
	}
	knownList := sortedKeys(known)

	checkString := func(path, str string, scope templateScope) {
		exprs, err := template.Parse(str)
		if err != nil {
			var se *template.SyntaxError
			off := d.pos.keyOffset(path)
			if errors.As(err, &se) {
				off = d.pos.templateOffset(path, str, se.Offset)
			}
			d.add(SeverityError, path, d.position(off), "%v", err)
			return
		}
		for _, e := range exprs {
			pos := d.position(d.pos.templateOffset(path, str, e.Start))
			name := e.Name
			switch {
			case scope.extras[name]:
			case contextOnly[name] != "":
				d.add(SeverityError, path, pos, "{{ %s }} is only available in %s", name, contextOnly[name])
			case strings.HasPrefix(name, "secrets."):
				secret := strings.TrimPrefix(name, "secrets.")
				if scope.secrets != "" {
					d.add(SeverityError, path, pos, "{{ %s }}: %s", name, scope.secrets)
				} else if !secretNames[secret] {
					d.add(SeverityError, path, pos, "unknown secret %q; declare it in [secrets] refs or generate%s", secret, suggest(secret, sortedKeys(secretNames)))
				}
			case name == path: // e.g. data.pg.url = "{{ data.pg.url }}"
				d.add(SeverityError, path, pos, "{{ %s }} refers to itself", name)
			case known[name]:
			default:
				if strings.HasPrefix(name, "data.") && strings.HasSuffix(name, ".url") {
					entry := strings.TrimSuffix(strings.TrimPrefix(name, "data."), ".url")
					if s.Data[entry] != nil {
						d.add(SeverityError, path, pos, "data.%s has no url; set url in [data.%s]", entry, entry)
						continue
					}
				}
				d.add(SeverityError, path, pos, "unknown template name %q%s", name, suggest(name, knownList))
			}
		}
	}

	var walk func(path string, v any, scope templateScope)
	walk = func(path string, v any, scope templateScope) {
		switch x := v.(type) {
		case string:
			checkString(path, x, scope)
		case []any:
			for i, e := range x {
				walk(elem(path, i), e, scope)
			}
		case map[string]any:
			for _, k := range sortedKeys(x) {
				walk(joinPath(path, k), x[k], scope)
			}
		}
	}

	none := templateScope{secrets: secretsElsewhere}
	for _, top := range sortedKeys(raw) {
		v := raw[top]
		switch top {
		case "profiles", "remote":
			continue
		case "services":
			m, _ := v.(map[string]any)
			for _, name := range sortedKeys(m) {
				scope := templateScope{secrets: fmt.Sprintf("needs secrets = true on service %q", name)}
				if svc := s.Services[name]; svc != nil && svc.Secrets {
					scope.secrets = ""
				}
				walk(joinPath("services", name), m[name], scope)
			}
		case "hooks":
			m, _ := v.(map[string]any)
			for _, point := range sortedKeys(m) {
				arr, _ := m[point].([]any)
				for i, h := range arr {
					hp := elem(joinPath("hooks", point), i)
					scope := templateScope{secrets: "needs secrets = true on this hook"}
					if hookSecrets[hp] {
						scope.secrets = ""
					}
					walk(hp, h, scope)
				}
			}
		case "env_file":
			m, _ := v.(map[string]any)
			for _, k := range sortedKeys(m) {
				scope := none
				if k == "vars" {
					scope = templateScope{secrets: "needs include_secrets = true in [env_file]"}
					if s.EnvFile.IncludeSecrets {
						scope.secrets = ""
					}
				}
				walk(joinPath("env_file", k), m[k], scope)
			}
		case "proxy", "secrets", "compose":
			m, _ := v.(map[string]any)
			for _, k := range sortedKeys(m) {
				path := joinPath(top, k)
				scope := none
				switch path {
				case "proxy.host":
					scope = templateScope{secrets: secretsElsewhere, extras: map[string]bool{"route": true, "domain": true}}
				case "secrets.run":
					scope = templateScope{secrets: secretsElsewhere, extras: map[string]bool{"ref": true}}
				case "compose.project":
					scope = templateScope{secrets: secretsElsewhere, extras: map[string]bool{"name": true}}
				}
				walk(path, m[k], scope)
			}
		default:
			walk(top, v, none)
		}
	}
}

func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return -1
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedInts(m map[int]string) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}
