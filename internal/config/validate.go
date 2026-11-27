package config

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/spwn-gg/envs/internal/template"
)

// validate runs the cross-reference and graph checks (PRD 001 FR-8, FR-9; PRD 014 FR-11) on a decoded spec.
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
	for i, p := range s.Ports {
		portNames[i] = p.Name
	}
	refPort := func(key, posPath, name string) {
		if _, ok := s.Port(name); !ok {
			d.errorAt(key, posPath, "unknown port %q%s", name, suggest(name, portNames))
		}
	}
	volumeNames := s.VolumeNames()
	refVolume := func(key, posPath, name string) {
		if s.Volumes[name] == nil {
			d.errorAt(key, posPath, "unknown volume %q%s", name, suggest(name, volumeNames))
		}
	}
	snapNames := sortedKeys(s.Snapshots)
	refSnapshot := func(key, posPath, name string) {
		if s.Snapshots[name] == nil {
			d.errorAt(key, posPath, "unknown snapshot %q%s", name, suggest(name, snapNames))
		}
	}
	secretNames := sortedKeys(s.Secrets)
	refSecrets := func(key string, names []string) {
		seen := map[string]bool{}
		for i, n := range names {
			switch {
			case s.Secrets[n] == nil:
				d.errorAt(key, elem(key, i), "unknown secret %q; declare it as [secrets.%s]%s", n, n, suggest(n, secretNames))
			case seen[n]:
				d.errorAt(key, elem(key, i), "%q is listed twice", n)
			}
			seen[n] = true
		}
	}

	// Provision hooks by name, for services' depends_on; a name two hooks share is ambiguous.
	provision := s.Hooks[HookProvision]
	hookByName := map[string]int{}
	ambiguous := map[string]bool{}
	for i, h := range provision {
		if _, dup := hookByName[h.Name]; dup {
			ambiguous[h.Name] = true
			continue
		}
		hookByName[h.Name] = i
	}
	for name := range ambiguous {
		delete(hookByName, name)
	}
	otherHookPoint := func(name string) HookPoint {
		for _, point := range HookPoints {
			if point == HookProvision {
				continue
			}
			for _, h := range s.Hooks[point] {
				if h.Name == name {
					return point
				}
			}
		}
		return ""
	}

	for _, name := range services {
		svc := s.Services[name]
		path := "services." + name
		dep := joinPath(path, "depends_on")
		for i, other := range svc.DependsOn {
			pos := elem(dep, i)
			_, isHook := hookByName[other]
			switch {
			case other == name:
				d.errorAt(dep, pos, "a service cannot depend on itself")
			case s.Services[other] != nil && isHook:
				d.errorAt(dep, pos, "%q names both a service and a provision hook; rename one", other)
			case s.Services[other] != nil, isHook:
			case ambiguous[other]:
				d.errorAt(dep, pos, "ambiguous hook name %q: two provision hooks share it; set name on them", other)
			case disabled[other]:
				d.errorAt(dep, pos, "service %q is disabled", other)
			case otherHookPoint(other) != "":
				d.errorAt(dep, pos, "%q is a %s hook; a service can only depend on services and provision hooks", other, otherHookPoint(other))
			default:
				d.errorAt(dep, pos, "unknown service or provision hook %q%s", other, suggest(other, append(services, sortedKeys(hookByName)...)))
			}
		}
		if r := svc.Healthcheck; r != nil {
			if r.TCP != "" {
				refPort(joinPath(path, "healthcheck.tcp"), joinPath(path, "healthcheck.tcp"), r.TCP)
			}
			if strings.HasPrefix(r.HTTP, "/") && !hasHTTPPort(s, name) {
				d.errorf(joinPath(path, "healthcheck.http"), "a path needs an http port on service %q; use a full URL or declare one in its ports", name)
			}
		}
		refSecrets(joinPath(path, "secrets"), svc.Secrets)
		for _, kind := range []ServiceHookKind{PostStart, PreStop} {
			list := svc.PostStart
			if kind == PreStop {
				list = svc.PreStop
			}
			for i, h := range list {
				refSecrets(joinPath(elem(joinPath(path, string(kind)), i), "secrets"), h.Secrets)
			}
		}
	}

	for _, name := range volumeNames {
		v := s.Volumes[name]
		path := "volumes." + name
		if v.Service == "" && !d.unownedReported[name] {
			d.errorf(path, "is not mounted by any service; add %q to the volumes of the service that owns it", name+":<mount>")
		}
		if snap := v.SourceSnapshot(); snap != "" {
			refSnapshot(joinPath(path, "source"), joinPath(path, "source"), snap)
		}
	}

	for _, name := range snapNames {
		snap := s.Snapshots[name]
		path := "snapshots." + name
		if snap.From != "empty" {
			refSnapshot(joinPath(path, "from"), joinPath(path, "from"), snap.From)
		}
		for i, n := range snap.Volumes {
			refVolume(joinPath(path, "volumes"), elem(joinPath(path, "volumes"), i), n)
		}
		for i, n := range snap.Services {
			refService(joinPath(path, "services"), elem(joinPath(path, "services"), i), n)
		}
	}

	for _, point := range HookPoints {
		for i, h := range s.Hooks[point] {
			hp := elem("hooks."+string(point), i)
			dep := joinPath(hp, "depends_on")
			for j, n := range h.DependsOn {
				refService(dep, elem(dep, j), n)
			}
			refSecrets(joinPath(hp, "secrets"), h.Secrets)
			if point == HookProvision && len(h.DependsOn) == 0 && len(s.Services) > 0 {
				d.warnf(hp, "provision hook %q has no depends_on, so no service is up when it runs and every service waits for it; add depends_on = [\"<service>\"] if it needs one", h.Name)
			}
		}
	}
	refSecrets("env_file.secrets", s.EnvFile.Secrets)

	for i, n := range s.Agent.ExecServices {
		refService("agent.exec_services", elem("agent.exec_services", i), n)
	}

	d.checkStartCycles(s)
	d.checkSnapshotCycles(s)
}

// hasHTTPPort reports whether the service declares an http port (the spec: a path uses the service's first one).
func hasHTTPPort(s *Spec, service string) bool {
	for _, p := range s.PortsOf(service) {
		if p.Protocol == ProtocolHTTP {
			return true
		}
	}
	return false
}

// checkStartCycles reports a cycle in the start graph, naming its chain.
func (d *decoder) checkStartCycles(s *Spec) {
	g := s.StartGraph()
	cycle := g.Cycle()
	if cycle == nil {
		return
	}
	display := func(n string) string {
		if i := HookIndex(n); i >= 0 {
			return fmt.Sprintf("provision hook %q", s.Hooks[HookProvision][i].Name)
		}
		return n
	}
	names := make([]string, len(cycle))
	for i, n := range cycle {
		names[i] = display(n)
	}
	key := "services." + cycle[0] + ".depends_on"
	if IsHook(cycle[0]) {
		key = cycle[0] + ".depends_on"
	}
	d.errorf(key, "depends_on cycle: %s", strings.Join(names, " -> "))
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
	// target describes the owner of the string for secret diagnostics ("service \"api\""); empty when secrets are
	// not available at all.
	target string
	// secrets are the secret names the target lists.
	secrets map[string]bool
	extras  map[string]bool
}

// contextOnly are names that exist only inside one key.
var contextOnly = map[string]string{"route": "proxy.host", "domain": "proxy.host"}

const secretsElsewhere = "secrets are only available in services, hooks, post_start and pre_stop entries that list them in secrets, and in [env_file] environment for the secrets [env_file] lists"

// checkTemplates validates every {{ name }} in every string of the document against the spec (PRD 001 FR-10,
// PRD 014 FR-10).
func (d *decoder) checkTemplates(s *Spec, raw map[string]any) {
	known := map[string]bool{
		"name": true, "env.id": true, "env.slug": true, "env.parent": true, "worktree.path": true,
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
	for name, v := range s.Volumes {
		known["volumes."+name+".path"] = true
		if v.URL != "" {
			known["volumes."+name+".url"] = true
		}
	}
	knownList := sortedKeys(known)
	// A file in the earlier shape has its ports under [ports.*], already reported (FR-13); their templates are not
	// also unknown names.
	if legacyPorts, ok := raw["ports"].(map[string]any); ok {
		for name := range legacyPorts {
			known["ports."+name] = true
			known["proxy."+name+".url"] = true
		}
	}
	secretNames := sortedKeys(s.Secrets)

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
				switch {
				case s.Secrets[secret] == nil:
					d.add(SeverityError, path, pos, "unknown secret %q; declare it as [secrets.%s]%s", secret, secret, suggest(secret, secretNames))
				case scope.target == "":
					d.add(SeverityError, path, pos, "{{ %s }}: %s", name, secretsElsewhere)
				case !scope.secrets[secret]:
					d.add(SeverityError, path, pos, "{{ %s }}: %q is not in the secrets list of %s; add secrets = [%q]", name, secret, scope.target, secret)
				}
			case name == path: // e.g. volumes.pg.url = "{{ volumes.pg.url }}"
				d.add(SeverityError, path, pos, "{{ %s }} refers to itself", name)
			case known[name]:
			case strings.HasPrefix(name, "data."):
				rest := strings.TrimPrefix(name, "data.")
				d.add(SeverityError, path, pos, "{{ %s }} is now {{ volumes.%s }}", name, rest)
			default:
				if strings.HasPrefix(name, "volumes.") && strings.HasSuffix(name, ".url") {
					entry := strings.TrimSuffix(strings.TrimPrefix(name, "volumes."), ".url")
					if s.Volumes[entry] != nil {
						d.add(SeverityError, path, pos, "volumes.%s has no url; set url in [volumes.%s]", entry, entry)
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
	withSecrets := func(target string, names []string) templateScope {
		sc := templateScope{target: target, secrets: map[string]bool{}}
		for _, n := range names {
			sc.secrets[n] = true
		}
		return sc
	}

	none := templateScope{}
	for _, top := range sortedKeys(raw) {
		v := raw[top]
		switch top {
		case "remote", "ports", "data", "compose", "profiles":
			continue // reserved, or the earlier shape (already reported)
		case "services":
			m, _ := v.(map[string]any)
			for _, name := range sortedKeys(m) {
				svc := s.Services[name]
				svcTable, _ := m[name].(map[string]any)
				var svcSecrets []string
				if svc != nil {
					svcSecrets = svc.Secrets
				}
				scope := withSecrets(fmt.Sprintf("service %q", name), svcSecrets)
				for _, k := range sortedKeys(svcTable) {
					kp := joinPath(joinPath("services", name), k)
					if (k == "post_start" || k == "pre_stop") && svc != nil {
						arr, _ := svcTable[k].([]any)
						list := svc.PostStart
						if k == "pre_stop" {
							list = svc.PreStop
						}
						for i, h := range arr {
							hs := scope
							if i < len(list) {
								hs = withSecrets(fmt.Sprintf("%s entry %q of service %q", k, list[i].Name, name), list[i].Secrets)
							}
							walk(elem(kp, i), h, hs)
						}
						continue
					}
					walk(kp, svcTable[k], scope)
				}
			}
		case "hooks":
			m, _ := v.(map[string]any)
			for _, point := range sortedKeys(m) {
				arr, _ := m[point].([]any)
				list := s.Hooks[HookPoint(point)]
				for i, h := range arr {
					hp := elem(joinPath("hooks", point), i)
					scope := none
					if i < len(list) {
						scope = withSecrets(fmt.Sprintf("hook %q", list[i].Name), list[i].Secrets)
					}
					walk(hp, h, scope)
				}
			}
		case "env_file":
			m, _ := v.(map[string]any)
			for _, k := range sortedKeys(m) {
				scope := none
				if k == "environment" {
					scope = withSecrets("[env_file]", s.EnvFile.Secrets)
				}
				walk(joinPath("env_file", k), m[k], scope)
			}
		case "proxy":
			m, _ := v.(map[string]any)
			for _, k := range sortedKeys(m) {
				path := joinPath(top, k)
				scope := none
				if path == "proxy.host" {
					scope = templateScope{extras: map[string]bool{"route": true, "domain": true}}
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
