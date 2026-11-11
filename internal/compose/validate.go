package compose

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/spwn-gg/envs/internal/config"
)

// Problem is one mismatch between spwn.toml and the Compose project (PRD 010 FR-2), keyed by the spwn.toml path it
// concerns so `spwn check` can place it at that key's file:line.
type Problem struct {
	Key     string
	Message string
}

// Validate checks every compose service of spec against the project: the Compose service exists, each mapped port
// is one it publishes or exposes, each owned data entry's mount is one of its volume targets, and nothing it uses
// (host networking, published port ranges) defeats per-env remapping.
func Validate(p *Project, spec *config.Spec) []Problem {
	var out []Problem
	add := func(key, format string, args ...any) {
		out = append(out, Problem{Key: key, Message: fmt.Sprintf(format, args...)})
	}
	for _, name := range spec.ServiceNames() {
		svc := spec.Services[name]
		if svc.Driver != config.DriverCompose {
			continue
		}
		path := "services." + name
		cs, ok := p.model.Services[svc.ComposeService]
		if !ok {
			if profiles := p.disabledBy(svc.ComposeService); len(profiles) > 0 {
				add(path+".compose", "Compose service %q is only active with profile %s; profiles are not supported, remove it from the "+
					"service's profiles", svc.ComposeService, strings.Join(profiles, ", "))
			} else {
				add(path+".compose", "unknown Compose service %q in %s; services are %s", svc.ComposeService,
					relFiles(p.WorkingDir, p.Files), quoteList(p.ServiceNames()))
			}
			continue
		}
		if cs.NetworkMode == "host" {
			add(path+".compose", "Compose service %q uses network_mode: host, whose ports cannot be remapped per env", svc.ComposeService)
		}
		for _, pc := range cs.Ports {
			if strings.Contains(pc.Published, "-") {
				add(path+".compose", "Compose service %q publishes the port range %s; name each port in [ports] and map them one by one",
					svc.ComposeService, pc.Published)
			}
		}
		known := containerPorts(cs)
		ports := make([]int, 0, len(svc.PortMap))
		for cport := range svc.PortMap {
			ports = append(ports, cport)
		}
		sort.Ints(ports)
		for _, cport := range ports {
			if _, ok := known[cport]; ok {
				continue
			}
			add(path+".ports."+strconv.Itoa(cport), "Compose service %q neither publishes nor exposes port %d%s", svc.ComposeService,
				cport, portHint(known))
		}
		targets := map[string]bool{}
		var targetList []string
		for _, v := range cs.Volumes {
			if v.Target != "" && !targets[v.Target] {
				targets[v.Target] = true
				targetList = append(targetList, v.Target)
			}
		}
		for _, dn := range sortedData(spec) {
			d := spec.Data[dn]
			if d.Kind != config.DataDir || (d.Service != name && svc.Data != dn) || d.Mount == "" {
				continue
			}
			if !targets[d.Mount] {
				hint := "; it declares no volumes"
				if len(targetList) > 0 {
					hint = "; its volume targets are " + quoteList(targetList)
				}
				add("data."+dn+".mount", "%q is not a volume target of Compose service %q%s", d.Mount, svc.ComposeService, hint)
			}
		}
	}
	return out
}

// containerPorts maps every container port a service publishes or exposes to its protocol.
func containerPorts(cs types.ServiceConfig) map[int]string {
	out := map[int]string{}
	for _, pc := range cs.Ports {
		proto := pc.Protocol
		if proto == "" {
			proto = "tcp"
		}
		out[int(pc.Target)] = proto
	}
	for _, e := range cs.Expose {
		spec, proto, _ := strings.Cut(e, "/")
		if proto == "" {
			proto = "tcp"
		}
		lo, hi, ok := strings.Cut(spec, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if ok {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		for port := a; port <= b && port-a < 65536; port++ {
			if _, set := out[port]; !set {
				out[port] = proto
			}
		}
	}
	return out
}

func portHint(known map[int]string) string {
	if len(known) == 0 {
		return "; add it to the service's ports or expose list"
	}
	ports := make([]int, 0, len(known))
	for p := range known {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	strs := make([]string, len(ports))
	for i, p := range ports {
		strs[i] = strconv.Itoa(p)
	}
	return "; it has " + strings.Join(strs, ", ")
}

func quoteList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = strconv.Quote(x)
	}
	return strings.Join(q, ", ")
}

func sortedData(spec *config.Spec) []string {
	names := make([]string, 0, len(spec.Data))
	for n := range spec.Data {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
