package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/template"
)

// stateDirName is the per-worktree state directory.
const stateDirName = ".spwn"

// worldContext is everything an env's templates, hooks and services can see. Secrets live only here, in memory.
type worldContext struct {
	e      *Engine
	spec   *config.Spec
	env    *registry.Env
	caller Caller
	// vars are template variables without secrets; secretVars adds "secrets.NAME" entries.
	vars       map[string]string
	secretVars map[string]string
	secrets    map[string]string
	// base is the environment every hook and service starts from: caller env, spwn vars, [env_file] environment.
	base []string
	// inside* are the same, seen from inside a container on the env's network (PRD 006 FR-9): container ports
	// for ports a container maps, service aliases as hosts, mounts as volume paths. insideBase is only the
	// automatic SPWN_* variables: a container gets no caller environment and no [env_file] (PRD 014 FR-16).
	insideVars, insideSecretVars map[string]string
	insideBase                   []string
}

// newWorldContext resolves the template context for env. Secrets are resolved from the caller's environment.
func (e *Engine) newWorldContext(ctx context.Context, spec *config.Spec, env *registry.Env, caller Caller) (*worldContext, error) {
	wc := &worldContext{e: e, spec: spec, env: env, caller: caller, vars: map[string]string{}, secrets: map[string]string{}}
	v := wc.vars
	v["name"] = spec.Name
	v["env.id"] = env.ID
	v["env.slug"] = env.Slug
	v["env.parent"] = env.Parent
	v["worktree.path"] = env.Worktree
	v["state.dir"] = stateDirOf(env)
	v["git.branch"], v["git.sha"] = gitHead(ctx, env.Worktree)
	for _, p := range spec.Ports {
		port := env.Ports[p.Name]
		v["ports."+p.Name] = strconv.Itoa(port)
		if p.Route != "" && spec.Proxy.Enabled {
			v["proxy."+p.Route+".url"] = e.proxyURL(spec, p.Route, env.Slug)
		}
	}
	for name := range spec.Services {
		v["services."+name+".host"] = "127.0.0.1"
	}
	// Volume paths first (urls may use them), then urls (PRD 003 FR-2).
	for _, name := range spec.VolumeNames() {
		v["volumes."+name+".path"] = env.Data[name].Path
	}
	for _, name := range spec.VolumeNames() {
		if u := spec.Volumes[name].URL; u != "" {
			val, err := template.Render(u, v)
			if err != nil {
				return nil, fmt.Errorf("volumes.%s.url: %w", name, err)
			}
			v["volumes."+name+".url"] = val
		}
	}

	if err := resolveSecrets(spec, caller, wc.secrets); err != nil {
		return nil, err
	}
	wc.secretVars = make(map[string]string, len(v)+len(wc.secrets))
	for k, val := range v {
		wc.secretVars[k] = val
	}
	for k, val := range wc.secrets {
		wc.secretVars["secrets."+k] = val
	}

	// The base environment: caller, then spwn variables, then env_file vars (which may use templates).
	base := append([]string(nil), caller.Environ...)
	base = append(base,
		"SPWN_ENV_ID="+env.ID,
		"SPWN_ENV_SLUG="+env.Slug,
		"SPWN_PARENT_ID="+env.Parent,
		"SPWN_WORKTREE="+env.Worktree,
		"SPWN_CONTEXT="+filepath.Join(stateDirOf(env), "context.json"),
	)
	for _, p := range spec.Ports {
		port := strconv.Itoa(env.Ports[p.Name])
		base = append(base, "SPWN_PORT_"+envName(p.Name)+"="+port, p.Env+"="+port)
	}
	base = append(base, e.urlEnv(spec, env)...)
	fileVars, err := wc.envFileVars(wc.secretVars)
	if err != nil {
		return nil, err
	}
	wc.base = append(base, fileVars...)
	if err := wc.buildInside(); err != nil {
		return nil, err
	}
	return wc, nil
}

// buildInside derives the in-container view of the context (PRD 006 FR-9).
func (wc *worldContext) buildInside() error {
	spec, env := wc.spec, wc.env
	insidePort := map[string]int{}
	for _, name := range spec.ServiceNames() {
		svc := spec.Services[name]
		if svc.Driver != config.DriverContainer && svc.Driver != config.DriverCompose {
			continue
		}
		for cport, pname := range svc.PortMap {
			insidePort[pname] = cport
		}
	}
	iv := make(map[string]string, len(wc.vars))
	for k, v := range wc.vars {
		iv[k] = v
	}
	for pname, cport := range insidePort {
		iv["ports."+pname] = strconv.Itoa(cport)
	}
	for name, svc := range spec.Services {
		if svc.Driver == config.DriverContainer || svc.Driver == config.DriverCompose {
			iv["services."+name+".host"] = name
		}
	}
	for name, vol := range spec.Volumes {
		if vol.Mount != "" {
			iv["volumes."+name+".path"] = vol.Mount
		}
	}
	for _, name := range spec.VolumeNames() {
		if u := spec.Volumes[name].URL; u != "" {
			val, err := template.Render(u, iv)
			if err != nil {
				return fmt.Errorf("volumes.%s.url: %w", name, err)
			}
			iv["volumes."+name+".url"] = val
		}
	}
	isv := make(map[string]string, len(iv)+len(wc.secrets))
	for k, v := range iv {
		isv[k] = v
	}
	for k, v := range wc.secrets {
		isv["secrets."+k] = v
	}
	wc.insideVars, wc.insideSecretVars = iv, isv

	wc.insideBase = append([]string{"SPWN_ENV_ID=" + env.ID, "SPWN_ENV_SLUG=" + env.Slug, "SPWN_PARENT_ID=" + env.Parent},
		wc.e.urlEnv(spec, env)...)
	return nil
}

// urlEnv is the automatic SPWN_URL_<ROUTE> variables: one preview URL per http port with a route, in port order,
// when the proxy is on (PRD 016 FR-3). Every service, hook and the env file get the same list; an app that builds
// absolute links for a browser (an OAuth callback, an email) needs the URL even from inside a container.
func (e *Engine) urlEnv(spec *config.Spec, env *registry.Env) []string {
	if !spec.Proxy.Enabled {
		return nil
	}
	var out []string
	for _, p := range spec.Ports {
		if p.Route != "" {
			out = append(out, "SPWN_URL_"+envName(p.Route)+"="+e.proxyURL(spec, p.Route, env.Slug))
		}
	}
	return out
}

// insidePortEnv is a container's port variables: SPWN_PORT_<NAME> and the env name of each port the service itself
// declares, with the container-side value (PRD 014 FR-16; decision 5).
func (wc *worldContext) insidePortEnv(service string) []string {
	var out []string
	for _, p := range wc.spec.PortsOf(service) {
		port := wc.insideVars["ports."+p.Name]
		out = append(out, "SPWN_PORT_"+envName(p.Name)+"="+port, p.Env+"="+port)
	}
	return out
}

// envFileVars renders [env_file] environment with vars (which include every secret; the parser only lets the
// listed ones through) and appends the values of the secrets [env_file] lists.
func (wc *worldContext) envFileVars(vars map[string]string) ([]string, error) {
	ef := wc.spec.EnvFile
	var out []string
	for _, k := range sortedKeys(ef.Environment) {
		val, err := template.Render(ef.Environment[k], vars)
		if err != nil {
			return nil, fmt.Errorf("env_file.environment.%s: %w", k, err)
		}
		out = append(out, k+"="+val)
	}
	for _, k := range ef.Secrets {
		if v, ok := wc.secrets[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out, nil
}

// renderInside expands a template as seen from inside a container. Secrets are available when the target lists
// any: the parser has already checked that a string only names the secrets of its own target.
func (wc *worldContext) renderInside(s string, secrets []string) (string, error) {
	if len(secrets) > 0 {
		return template.Render(s, wc.insideSecretVars)
	}
	return template.Render(s, wc.insideVars)
}

// insideEnviron is the environment of a command inside service's container: the automatic variables, the
// service's own port variables, extra (rendered inside), and the listed secrets; later entries win. Nothing from
// the caller's environment or [env_file] reaches a container (PRD 014 FR-16).
func (wc *worldContext) insideEnviron(service string, extra map[string]string, secrets []string) ([]string, error) {
	out := append([]string(nil), wc.insideBase...)
	out = append(out, wc.insidePortEnv(service)...)
	for _, k := range sortedKeys(extra) {
		val, err := wc.renderInside(extra[k], secrets)
		if err != nil {
			return nil, fmt.Errorf("environment.%s: %w", k, err)
		}
		out = append(out, k+"="+val)
	}
	out = append(out, wc.secretEnv(secrets)...)
	return dedupeEnv(out), nil
}

// secretEnv returns NAME=value for the listed secrets that resolved (FR-17: a target gets exactly its list).
func (wc *worldContext) secretEnv(secrets []string) []string {
	var out []string
	for _, k := range secrets {
		if v, ok := wc.secrets[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// dedupeEnv keeps the last value of each name, in first-seen order.
func dedupeEnv(env []string) []string {
	last := map[string]int{}
	for i, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		last[name] = i
	}
	out := make([]string, 0, len(last))
	for i, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if last[name] == i {
			out = append(out, kv)
		}
	}
	return out
}

func (e *Engine) proxyURL(spec *config.Spec, route, slug string) string {
	host, err := template.Render(spec.Proxy.Host, map[string]string{
		"route": route, "env.slug": slug, "domain": spec.Proxy.Domain,
	})
	if err != nil || host == "" {
		host = route + "." + slug + "." + spec.Proxy.Domain
	}
	if e.deps.ProxyListen == 80 {
		return "http://" + host
	}
	return "http://" + host + ":" + strconv.Itoa(e.deps.ProxyListen)
}

// render expands a template, with secrets available when the target lists any (see renderInside).
func (wc *worldContext) render(s string, secrets []string) (string, error) {
	if len(secrets) > 0 {
		return template.Render(s, wc.secretVars)
	}
	return template.Render(s, wc.vars)
}

// environ returns base plus extra (rendered "K=V" pairs) plus the listed secrets.
func (wc *worldContext) environ(extra map[string]string, secrets []string) ([]string, error) {
	out := append([]string(nil), wc.base...)
	for _, k := range sortedKeys(extra) {
		val, err := wc.render(extra[k], secrets)
		if err != nil {
			return nil, fmt.Errorf("environment.%s: %w", k, err)
		}
		out = append(out, k+"="+val)
	}
	return append(out, wc.secretEnv(secrets)...), nil
}

// writeContextFile writes .spwn/context.json: every template variable except secrets (FR-14).
func (wc *worldContext) writeContextFile() error {
	path := filepath.Join(stateDirOf(wc.env), "context.json")
	b, err := json.MarshalIndent(wc.vars, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'))
}

// prepareStateDir creates the env's state directory with logs/ and hooks/, and a .gitignore in the worktree's .spwn/
// that hides it from git.
func prepareStateDir(env *registry.Env) error {
	dir := stateDirOf(env)
	for _, d := range []string{dir, filepath.Join(dir, "logs"), filepath.Join(dir, "hooks")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	gi := filepath.Join(env.Worktree, stateDirName, ".gitignore")
	if _, err := os.Stat(gi); os.IsNotExist(err) {
		return os.WriteFile(gi, []byte("*\n"), 0o644)
	}
	return nil
}

// resolveSecrets fills out with every [secrets.<NAME>]: environment secrets from the caller's environment,
// generated ones with a fresh value per env. file and ref secrets are refused until R20 (PRD 014 FR-17). A missing
// required secret fails; an optional one is absent from every target.
func resolveSecrets(spec *config.Spec, caller Caller, out map[string]string) error {
	var missing []string
	for _, name := range sortedKeys(spec.Secrets) {
		sec := spec.Secrets[name]
		switch sec.Source() {
		case "environment":
			val, ok := caller.Getenv(sec.Environment)
			if !ok {
				if sec.Required {
					missing = append(missing, fmt.Sprintf("%s (from $%s)", name, sec.Environment))
				}
				continue
			}
			out[name] = val
		case "generate":
			buf := make([]byte, 32)
			if _, err := rand.Read(buf); err != nil {
				return fmt.Errorf("generating secret %s: %w", name, err)
			}
			out[name] = hex.EncodeToString(buf)
		default:
			return fmt.Errorf("secrets.%s: %s secrets %w (arrive with R20)", name, sec.Source(), ErrUnsupported)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("unresolved secrets: %s", strings.Join(missing, ", "))
	}
	return nil
}

func gitHead(ctx context.Context, dir string) (branch, sha string) {
	run := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return run("rev-parse", "--abbrev-ref", "HEAD"), run("rev-parse", "HEAD")
}

func envName(name string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
