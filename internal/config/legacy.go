package config

import "strconv"

// This file is PRD 014 FR-13: every key of the earlier spwn.toml shape ([ports.*], [data.*], stage, ready, in, one
// [secrets] table, ...) gets one error naming the old key and its replacement, at the old key's line, instead of
// the generic "unknown key" message. The table is in the PRD under Interface.

// legacy reports k, when present, with a message about its replacement, and declares it so finish stays quiet.
func (t *tbl) legacy(k, format string, args ...any) {
	if t.has(k) {
		t.d.errorf(t.key(k), format, args...)
	}
}

// legacyTopLevel reports the top-level tables and keys the earlier shape had.
func (d *decoder) legacyTopLevel(top *tbl, raw map[string]any) {
	if v, ok := top.declare("ports"); ok {
		pt := d.table("ports", v)
		for _, n := range pt.entries() {
			svc := portOwnerInLegacyFile(raw, n)
			d.errorf(pt.key(n), "ports moved onto services: declare ports = [%q] (or [[services.%s.ports]] with name = %q) on the service that listens on it",
				n, svc, n)
		}
	}
	if v, ok := top.declare("data"); ok {
		dt := d.table("data", v)
		for _, n := range dt.entries() {
			mount := "<mount>"
			if m, ok := dt.m[n].(map[string]any); ok {
				mount = stringOr(m["mount"], mount)
			}
			d.errorf(dt.key(n), "is now [volumes.%s], mounted by its service with volumes = [%q]; service and mount move to that entry", n, n+":"+mount)
		}
	}
	if top.has("compose") {
		d.errorf("compose", `is now include = ["docker-compose.yml"] (Compose includes arrive with PRD 010)`)
	}
	top.legacy("extends", "is now include")
	if v, ok := top.declare("profiles"); ok {
		pt := d.table("profiles", v)
		for _, n := range pt.entries() {
			d.errorf(pt.key(n), "profile overlays were removed; put profiles = [%q] on each service of the profile, or use %s", n, LocalFileName)
		}
	}
}

// portOwnerInLegacyFile finds the service whose earlier-shape ports table ({ 5432 = "<n>" }) names port n.
func portOwnerInLegacyFile(raw map[string]any, n string) string {
	services, _ := raw["services"].(map[string]any)
	for _, name := range sortedKeys(services) {
		svc, _ := services[name].(map[string]any)
		ports, _ := svc["ports"].(map[string]any)
		for _, v := range ports {
			if v == n {
				return name
			}
		}
	}
	return "<svc>"
}

// legacyServiceKeys reports the earlier shape's service keys.
func (d *decoder) legacyServiceKeys(t *tbl) {
	t.legacy("stage", "was removed; a service a provision hook depends_on starts before provisioning, every other service after it")
	t.legacy("ready", "is now healthcheck")
	t.legacy("env", "is now environment")
	t.legacy("cwd", "is now working_dir")
	t.legacy("stop_timeout", "is now stop_grace_period")
	if v, ok := t.declare("data"); ok {
		name := stringOr(v, "<d>")
		mount := "<mount>"
		if data, _ := d.raw["data"].(map[string]any); data != nil {
			if m, _ := data[name].(map[string]any); m != nil {
				mount = stringOr(m["mount"], mount)
			}
		}
		d.errorf(t.key("data"), "is now volumes = [%s] (or [%q] for a host process)", strconv.Quote(name+":"+mount), name)
	}
	t.legacy("compose", `Compose services come from include = ["docker-compose.yml"] (PRD 010)`)
}
