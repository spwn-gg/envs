package config

import (
	"sort"
	"strconv"
	"strings"
)

// StartGraph is the dependency graph `up` follows (PRD 014 FR-14): one graph of the services spwn starts and the
// provision hooks. A node starts (or runs) when every node it depends on is done; independent nodes start together.
//
// Nodes are named by service name, or by HookNode(i) for the i-th provision hook. Edges:
//   - a service depends on each entry of its depends_on (a service, or a provision hook by name);
//   - a provision hook depends on each service in its depends_on, and on the hook before it (file order);
//   - every service no provision hook depends on, directly or through other services' depends_on, depends on the
//     last provision hook, so it starts after provisioning.
//
// External services are never started and never appear; a dependency on one is already satisfied.
type StartGraph struct {
	// Nodes in a deterministic order: services sorted by name, then hooks in file order.
	Nodes []string
	// Deps maps a node to the nodes it waits for, each sorted.
	Deps map[string][]string
	// Infra are the services some provision hook depends on, directly or transitively: they start before
	// provisioning.
	Infra map[string]bool
}

const hookNodePrefix = "hooks.provision["

// HookNode is the graph node of the i-th provision hook.
func HookNode(i int) string { return hookNodePrefix + strconv.Itoa(i) + "]" }

// HookIndex returns the provision hook index a node names, or -1 for a service.
func HookIndex(node string) int {
	if !strings.HasPrefix(node, hookNodePrefix) || !strings.HasSuffix(node, "]") {
		return -1
	}
	i, err := strconv.Atoi(node[len(hookNodePrefix) : len(node)-1])
	if err != nil {
		return -1
	}
	return i
}

// IsHook reports whether node names a provision hook.
func IsHook(node string) bool { return HookIndex(node) >= 0 }

// StartGraph builds the start graph of the spec. Names in depends_on that resolve to nothing are skipped: validate
// has already reported them.
func (s *Spec) StartGraph() StartGraph {
	g := StartGraph{Deps: map[string][]string{}, Infra: map[string]bool{}}
	hooks := s.Hooks[HookProvision]
	hookByName := map[string]int{}
	for i, h := range hooks {
		if _, dup := hookByName[h.Name]; !dup {
			hookByName[h.Name] = i
		}
	}
	started := func(name string) bool {
		svc, ok := s.Services[name]
		return ok && svc.Driver != DriverExternal
	}
	for _, name := range s.ServiceNames() {
		if started(name) {
			g.Nodes = append(g.Nodes, name)
		}
	}
	for i := range hooks {
		g.Nodes = append(g.Nodes, HookNode(i))
	}
	add := func(from, to string) {
		for _, d := range g.Deps[from] {
			if d == to {
				return
			}
		}
		g.Deps[from] = append(g.Deps[from], to)
	}
	for _, name := range s.ServiceNames() {
		if !started(name) {
			continue
		}
		for _, dep := range s.Services[name].DependsOn {
			switch {
			case dep == name:
			case started(dep):
				add(name, dep)
			case s.Services[dep] == nil:
				if i, ok := hookByName[dep]; ok {
					add(name, HookNode(i))
				}
			}
		}
	}
	for i, h := range hooks {
		if i > 0 {
			add(HookNode(i), HookNode(i-1))
		}
		for _, dep := range h.DependsOn {
			if started(dep) {
				add(HookNode(i), dep)
				g.markInfra(s, dep)
			}
		}
	}
	if n := len(hooks); n > 0 {
		for _, name := range s.ServiceNames() {
			if started(name) && !g.Infra[name] {
				add(name, HookNode(n-1))
			}
		}
	}
	for _, deps := range g.Deps {
		sort.Strings(deps)
	}
	return g
}

// markInfra marks a service and, through depends_on, the services it needs as infra.
func (g *StartGraph) markInfra(s *Spec, name string) {
	if g.Infra[name] {
		return
	}
	svc, ok := s.Services[name]
	if !ok || svc.Driver == DriverExternal {
		return
	}
	g.Infra[name] = true
	for _, dep := range svc.DependsOn {
		g.markInfra(s, dep)
	}
}

// Cycle returns one dependency cycle as a chain that starts and ends at the same node, or nil.
func (g StartGraph) Cycle() []string {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	var stack []string
	var found []string
	var visit func(n string)
	visit = func(n string) {
		if found != nil {
			return
		}
		state[n] = visiting
		stack = append(stack, n)
		for _, dep := range g.Deps[n] {
			switch state[dep] {
			case visiting:
				for i, x := range stack {
					if x == dep {
						found = append(append([]string(nil), stack[i:]...), dep)
						return
					}
				}
			case unvisited:
				visit(dep)
				if found != nil {
					return
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = done
	}
	for _, n := range g.Nodes {
		if state[n] == unvisited {
			visit(n)
		}
		if found != nil {
			return found
		}
	}
	return nil
}

// Order returns the nodes in batches: each batch holds the nodes whose dependencies are all in earlier batches.
// It returns ok = false when a cycle (or an edge to an unknown node) leaves nodes that can never start.
func (g StartGraph) Order() (batches [][]string, ok bool) {
	done := map[string]bool{}
	pending := map[string]bool{}
	for _, n := range g.Nodes {
		pending[n] = true
	}
	for len(pending) > 0 {
		var batch []string
		for _, n := range g.Nodes {
			if !pending[n] {
				continue
			}
			ready := true
			for _, d := range g.Deps[n] {
				if !done[d] {
					ready = false
					break
				}
			}
			if ready {
				batch = append(batch, n)
			}
		}
		if len(batch) == 0 {
			return batches, false
		}
		for _, n := range batch {
			done[n] = true
			delete(pending, n)
		}
		batches = append(batches, batch)
	}
	return batches, true
}
