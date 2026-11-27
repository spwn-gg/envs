package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// This file is PRD 010's half of the parser: a Compose file in include is loaded exactly as docker compose loads it
// (package compose), and its services appear in the Spec by their Compose names with Driver compose. A
// [services.<name>] table of that name adds spwn's common keys to the service; [volumes.<name>] adds fork settings
// to a Compose named volume, whose owner and mount come from the Compose file. Published ports are remapped into the
// env's block and named after the service (`db`, then `db-5433` for a second one) unless the service's ports array
// names them.

// composeInclude is one Compose file an include lists, with where it was listed.
type composeInclude struct {
	key  string // include[i]
	pos  Position
	path string // absolute
}

// describeCompose names the Compose files for messages.
func (d *decoder) describeCompose() string {
	if d.compose == nil {
		return "the included Compose file"
	}
	return d.compose.FileList()
}

// composePos is the key path diagnostics about a Compose service are placed at: its [services.<name>] table when
// the file has one, else the include entry that brought the Compose file in.
func (d *decoder) composePos(path string) string {
	if _, ok := d.pos.keys[path]; ok {
		return path
	}
	return d.composeInclude
}

// decodeCompose adds the project's services to s, fills every compose service from the Compose file (depends_on,
// profiles, health check), names the published ports no ports array named, checks the ports a ports array did name,
// and gives [volumes.<name>] tables of Compose named volumes their owner and mount. It returns the ports it named.
func (d *decoder) decodeCompose(s *Spec) []portDecl {
	p := d.compose
	if p == nil {
		return nil
	}
	var decls []portDecl
	for _, name := range p.ServiceNames() {
		cs, _ := p.Service(name)
		svc, declared := s.Services[name]
		if declared && svc.Driver != DriverCompose {
			continue // reported by decodeServices: a run, image or url service shadows it
		}
		path := "services." + name
		if !declared {
			if !identRE.MatchString(name) {
				d.add(SeverityError, path, d.at(d.composeInclude), "Compose service %q cannot be a spwn service: names start with a letter or _ and use letters, digits, _ or -", name)
				continue
			}
			svc = &Service{Name: name, Driver: DriverCompose, Environment: map[string]string{}, PortMap: map[int]string{},
				Restart: RestartOnFailure}
			s.Services[name] = svc
		}
		posPath := d.composePos(path)
		if cs.NetworkMode == "host" {
			d.errorAt(path, posPath, "Compose service %q uses network_mode: host, whose ports cannot be remapped per env", name)
		}
		for _, dep := range cs.DependsOn {
			if p.HasService(dep) && !contains(svc.DependsOn, dep) {
				svc.DependsOn = append(svc.DependsOn, dep)
				if d.composeDeps[name] == nil {
					d.composeDeps[name] = map[string]bool{}
				}
				d.composeDeps[name][dep] = true
			}
		}
		for _, pr := range cs.Profiles {
			if !contains(svc.Profiles, pr) {
				svc.Profiles = append(svc.Profiles, pr)
			}
		}
		if svc.Healthcheck == nil && cs.Healthcheck != "" {
			// Compose health checks are honoured as healthcheck.cmd (spec, "Including Compose files").
			svc.Healthcheck = &Healthcheck{Cmd: cs.Healthcheck, Timeout: 60 * time.Second, Interval: 500 * time.Millisecond}
		}

		known := p.ContainerPorts(name)
		portsKey := joinPath(path, "ports")
		for _, cport := range sortedInts(svc.PortMap) {
			if _, ok := known[cport]; !ok {
				d.errorAt(portsKey, portsKey, "Compose service %q neither publishes nor exposes port %d%s", name, cport, portHint(known))
			}
		}
		for i, pc := range cs.Ports {
			if strings.Contains(pc.Published, "-") {
				d.errorAt(path, posPath, "Compose service %q publishes the port range %s, which cannot be remapped per env; publish each port on its own",
					name, pc.Published)
				continue
			}
			if _, mapped := svc.PortMap[pc.Target]; mapped {
				continue
			}
			pname := portIdent(name)
			if i > 0 {
				pname += "-" + strconv.Itoa(pc.Target)
			}
			decl := portDecl{path: posPath, auto: true}
			decl.Port = Port{Name: pname, Service: name, Target: pc.Target, Protocol: ProtocolHTTP, Route: pname, Env: defaultPortEnv(pname)}
			svc.PortMap[pc.Target] = pname
			decls = append(decls, decl)
		}
	}

	for _, vname := range sortedKeys(s.Volumes) {
		v := s.Volumes[vname]
		if !p.HasVolume(vname) {
			continue
		}
		path := "volumes." + vname
		mounts := p.MountsOf(vname)
		switch {
		case v.Service != "":
			for _, m := range mounts {
				if m.Service != v.Service {
					d.errorf(path, "volume %q is mounted by service %q and by Compose service %q; a volume has one owner", vname, v.Service, m.Service)
					break
				}
			}
		case len(mounts) == 0:
			d.errorf(path, "Compose volume %q is mounted by no Compose service, so there is no data to fork", vname)
			d.unownedReported[vname] = true
		case len(mounts) > 1:
			names := make([]string, len(mounts))
			for i, m := range mounts {
				names[i] = m.Service
			}
			d.errorf(path, "Compose volume %q is mounted by services %s; a volume has one owner, so spwn cannot fork it", vname, quoteList(names))
			d.unownedReported[vname] = true
		default:
			v.Service, v.Mount, v.ReadOnly = mounts[0].Service, mounts[0].Target, mounts[0].ReadOnly
		}
	}
	return decls
}

// portIdent makes a Compose service name a valid port name.
func portIdent(service string) string {
	return strings.ReplaceAll(service, ".", "-")
}

func portHint(known map[int]string) string {
	if len(known) == 0 {
		return "; add it to the service's ports or expose list in the Compose file"
	}
	ports := sortedInts(known)
	strs := make([]string, len(ports))
	for i, p := range ports {
		strs[i] = strconv.Itoa(p)
	}
	return "; it has " + strings.Join(strs, ", ")
}

func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// composeServiceNote explains, for a service with no run, image or url, that it may be a Compose service.
func (d *decoder) composeServiceNote(name string) string {
	if d.compose == nil {
		return ""
	}
	return fmt.Sprintf(", or the name of a service in %s (which are %s)", d.compose.FileList(), quoteList(d.compose.ServiceNames()))
}
