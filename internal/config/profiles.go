package config

import (
	"fmt"
	"strconv"
	"strings"
)

// This file is PRD 014 FR-9: profiles follow Compose. A service with a non-empty profiles list starts only when one
// of its profiles is selected (spwn up --profile, SPWN_PROFILE). The whole file is validated as written first (so
// spwn check reads every service), then the unselected services are dropped from the typed spec with the ports,
// volumes and post_start entries they own, and anything still in the spec that names one is an error.

// applyProfiles drops the services whose profiles are all unselected and reports what still refers to them.
func (d *decoder) applyProfiles(s *Spec) {
	selected := map[string]bool{}
	for i, p := range d.profiles {
		if !contains(s.Profiles, p) {
			declared := "declares no profiles"
			if len(s.Profiles) > 0 {
				declared = "declares " + quoteList(s.Profiles)
			}
			d.add(SeverityError, "profiles", Position{File: d.file, Line: 1, Column: 1}, "unknown profile %q (selection %d); this file %s", p, i+1, declared)
		}
		selected[p] = true
	}
	dropped := map[string]*Service{}
	for name, svc := range s.Services {
		if len(svc.Profiles) == 0 {
			continue
		}
		active := false
		for _, p := range svc.Profiles {
			active = active || selected[p]
		}
		if !active {
			dropped[name] = svc
		}
	}
	if len(dropped) == 0 {
		return
	}
	why := func(name string) string {
		svc := dropped[name]
		return fmt.Sprintf("service %q is only in %s %s; select one with --profile", name, plural(len(svc.Profiles), "profile", "profiles"), quoteList(svc.Profiles))
	}
	refList := func(key string, names []string, droppedName func(string) (string, bool)) {
		for i, n := range names {
			if msg, ok := droppedName(n); ok {
				d.errorAt(key, elem(key, i), "%s", msg)
			}
		}
	}
	isDropped := func(n string) (string, bool) {
		if _, ok := dropped[n]; ok {
			return why(n), true
		}
		return "", false
	}
	ownedByDropped := func(n string) (string, bool) {
		if v := s.Volumes[n]; v != nil {
			if _, ok := dropped[v.Service]; ok {
				return fmt.Sprintf("volume %q belongs to %s, which %s", n, strconv.Quote(v.Service), strings.TrimPrefix(why(v.Service), fmt.Sprintf("service %q ", v.Service))), true
			}
		}
		return "", false
	}

	for _, name := range s.ServiceNames() {
		if _, gone := dropped[name]; gone {
			continue
		}
		svc := s.Services[name]
		if cd := d.composeDeps[name]; len(cd) > 0 {
			// A dependency copied from the Compose file on a service its profile left out goes quietly, as docker
			// compose leaves it out; only what spwn.yaml wrote is an error.
			svc.DependsOn = keep(svc.DependsOn, func(n string) bool { _, gone := dropped[n]; return !gone || !cd[n] })
		}
		refList("services."+name+".depends_on", svc.DependsOn, isDropped)
	}
	for i, h := range s.Hooks[HookProvision] {
		refList(joinPath(elem("hooks.provision", i), "depends_on"), h.DependsOn, isDropped)
	}
	var defaultedServices []string
	for _, name := range sortedKeys(s.Snapshots) {
		snap := s.Snapshots[name]
		path := "snapshots." + name
		if d.explicit[path+".services"] {
			refList(path+".services", snap.Services, isDropped)
		} else {
			defaultedServices = append(defaultedServices, name)
		}
		if d.explicit[path+".volumes"] {
			refList(path+".volumes", snap.Volumes, ownedByDropped)
		} else {
			snap.Volumes = keep(snap.Volumes, func(n string) bool { _, gone := ownedByDropped(n); return !gone })
		}
	}
	if d.explicit["agent.exec_services"] {
		refList("agent.exec_services", s.Agent.ExecServices, isDropped)
	} else {
		s.Agent.ExecServices = keep(s.Agent.ExecServices, func(n string) bool { _, gone := dropped[n]; return !gone })
	}

	// Drop the services with everything they own.
	for name := range dropped {
		delete(s.Services, name)
	}
	s.Ports = keepPorts(s.Ports, func(p Port) bool { _, gone := dropped[p.Service]; return !gone })
	for name, v := range s.Volumes {
		if _, gone := dropped[v.Service]; gone {
			delete(s.Volumes, name)
		}
	}
	// A defaulted snapshot service list is the owners of its volumes and their dependencies, over what is left.
	for _, name := range defaultedServices {
		s.Snapshots[name].Services = snapshotServices(s, s.Snapshots[name].Volumes)
	}
}

func keep(xs []string, ok func(string) bool) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if ok(x) {
			out = append(out, x)
		}
	}
	return out
}

func keepPorts(ps []Port, ok func(Port) bool) []Port {
	var out []Port
	for _, p := range ps {
		if ok(p) {
			out = append(out, p)
		}
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
