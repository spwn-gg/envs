// Package scaffold implements `spwn init` (R13, PRD 011): it drafts a spwn.toml from the repository's Compose
// file, or a minimal one when there is none. Draft is pure apart from reading the Compose files: it runs no docker
// command, makes no network call and writes nothing; the CLI writes the result.
package scaffold

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/spwn-gg/envs/internal/config"
)

// Options configures Draft.
type Options struct {
	// ProjectDir is the worktree root, where spwn.toml will live and where Compose files are looked for.
	ProjectDir string
	// ComposeFiles are the Compose files to read (--compose, repeatable); empty uses docker compose's default
	// discovery in ProjectDir. Relative paths resolve against ProjectDir.
	ComposeFiles []string
	// GOOS steers platform-specific advice; defaults to runtime.GOOS.
	GOOS string
	// Env is the environment Compose interpolation reads (${VAR}); nil means os.Environ(). Tests pass a fixed one.
	Env []string
}

// Result is a drafted spwn.toml with what the draft says about itself, for the next-steps summary and --json.
type Result struct {
	// TOML is the draft; it has passed the same loader as `spwn check`.
	TOML []byte
	// Name is the project name the draft sets.
	Name string
	// Files are the Compose files used, relative to the project directory; empty for the minimal draft.
	Files    []string
	Services []ServiceSummary
	Ports    []PortSummary
	// Notes are the things the user should check, in the order the summary prints them.
	Notes []string
}

// ServiceSummary describes one drafted service.
type ServiceSummary struct {
	Name    string   `json:"name"`
	Compose string   `json:"compose,omitempty"`
	Stage   string   `json:"stage"`
	Ports   []string `json:"ports,omitempty"`
	Data    string   `json:"data,omitempty"`
	Fork    string   `json:"fork,omitempty"`
	Ready   string   `json:"ready,omitempty"`
}

// PortSummary describes one drafted port.
type PortSummary struct {
	Name      string `json:"name"`
	Container int    `json:"container_port"`
	Protocol  string `json:"protocol"`
	Service   string `json:"service"`
}

// Draft returns a proposed spwn.toml for opts.ProjectDir. It fails when a Compose file cannot be loaded, and with
// a "this is a bug" error when the draft would not pass `spwn check`.
func Draft(ctx context.Context, opts Options) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(opts.ProjectDir)
	if err != nil {
		return nil, fmt.Errorf("resolving project directory: %w", err)
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	env := opts.Env
	if env == nil {
		env = os.Environ()
	}

	files := make([]string, 0, len(opts.ComposeFiles))
	for _, f := range opts.ComposeFiles {
		if !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		if _, err := os.Stat(f); err != nil {
			return nil, fmt.Errorf("compose file: %w", err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		if files, err = discoverComposeFiles(dir); err != nil {
			return nil, err
		}
	}

	var d *draft
	if len(files) == 0 {
		d = minimalDraft(dir)
	} else {
		cp, err := loadCompose(ctx, dir, files, env)
		if err != nil {
			return nil, err
		}
		d = analyse(cp, dir, opts.GOOS)
	}

	toml := render(d)
	if _, diags, err := config.LoadBytes(filepath.Join(dir, config.FileName), toml); err != nil {
		return nil, fmt.Errorf("checking the draft: %w", err)
	} else if config.HasErrors(diags) {
		msgs := make([]string, 0, len(diags))
		for _, dg := range diags {
			if dg.Severity == config.SeverityError {
				msgs = append(msgs, config.FormatDiagnostic(dg))
			}
		}
		return nil, fmt.Errorf("spwn init drafted a spwn.toml that does not pass spwn check; this is a bug in spwn, please report it with your Compose file:\n  %s",
			strings.Join(msgs, "\n  "))
	}
	return d.result(toml), nil
}

// draft is the drafted document before rendering.
type draft struct {
	dir      string
	files    []string
	name     string
	minimal  bool
	ports    []portDecl
	services []serviceDecl
	data     []dataDecl
	// dbData names the data entries of databases, for the commented snapshot example.
	dbData []string
	notes  []string
}

type portDecl struct {
	name      string
	container int
	protocol  string
	service   string
	comment   string
}

type portMapping struct {
	container int
	name      string
}

type serviceDecl struct {
	name    string
	compose string
	stage   string
	image   string // for the stage comment
	ports   []portMapping
	data    string
	fork    string
	ready   string // rendered inline table body, e.g. `cmd = "pg_isready -h 127.0.0.1"`
	readyC  string // comment on the ready line
	readyS  string // readiness for the summary
	trailer []string
	stageC  string
}

type dataDecl struct {
	name    string
	service string
	mount   string
	mountC  string
	fork    string
	forkC   string
	url     string
	urlC    string
}

func (d *draft) result(toml []byte) *Result {
	r := &Result{TOML: toml, Name: d.name, Files: d.files, Notes: d.notes}
	for _, p := range d.ports {
		r.Ports = append(r.Ports, PortSummary{Name: p.name, Container: p.container, Protocol: p.protocol, Service: p.service})
	}
	for _, s := range d.services {
		ss := ServiceSummary{Name: s.name, Compose: s.compose, Stage: s.stage, Data: s.data, Fork: s.fork, Ready: s.readyS}
		for _, pm := range s.ports {
			ss.Ports = append(ss.Ports, pm.name)
		}
		r.Services = append(r.Services, ss)
	}
	return r
}

// minimalDraft is what `spwn init` writes without a Compose file (FR-1): version, name and an example run service.
func minimalDraft(dir string) *draft {
	d := &draft{dir: dir, name: spwnName(filepath.Base(dir)), minimal: true}
	d.ports = []portDecl{{name: "app", container: 0, protocol: "http", service: "app",
		comment: "http, so the env gets a preview URL; the service reads the host port from $APP_PORT"}}
	d.services = []serviceDecl{{name: "app", stage: "app", ports: []portMapping{{0, "app"}},
		trailer: []string{`# TODO spwn init: replace run with the command that starts your app on $APP_PORT, and add a readiness check such as ready = { http = "/healthz" }`}}}
	d.notes = []string{"no Compose file found in " + dir + "; the draft has one placeholder service, replace its run command"}
	return d
}

// analyse turns a loaded Compose project into a draft (FR-3 to FR-8, FR-11).
func analyse(cp *composeProject, dir, goos string) *draft {
	p := cp.project
	d := &draft{dir: dir, files: cp.files, name: spwnName(p.Name)}
	if d.name == "" {
		d.name = spwnName(filepath.Base(dir))
	}
	usedPorts := map[string]bool{}
	usedData := map[string]bool{}
	usedSvc := map[string]bool{}

	for _, name := range cp.order {
		svc, ok := p.Services[name]
		if !ok {
			if _, disabled := p.DisabledServices[name]; disabled {
				d.notes = append(d.notes, fmt.Sprintf("%s: behind a Compose profile; left out, as docker compose up would", name))
			}
			continue
		}
		key := uniqueIdent(ident(name), usedSvc)
		sd := serviceDecl{name: key, compose: name, stage: "app", image: svc.Image}
		known := recogniseImage(svc.Image)
		if svc.Build != nil {
			known = nil
		}

		// Ports (FR-5).
		hostNet := svc.NetworkMode == "host"
		if hostNet && len(svc.Ports) > 0 {
			d.notes = append(d.notes, fmt.Sprintf("%s: network_mode: host; its ports cannot be remapped per env and are left out (PRD 010)", name))
		}
		published := publishedPorts(svc)
		for _, pc := range published {
			if hostNet {
				break
			}
			if strings.Contains(pc.Published, "-") {
				d.notes = append(d.notes, fmt.Sprintf("%s: port range %s is left out; name each port you need (PRD 010)", name, pc.Published))
				continue
			}
			target := int(pc.Target)
			if sd.hasPort(target) {
				continue
			}
			pd := portDecl{container: target, service: key, protocol: "http"}
			kp, isKnown := knownPort{}, false
			if known != nil {
				kp, isKnown = known.ports[target]
			}
			if !isKnown {
				kp, isKnown = wellKnownPorts[target]
			}
			switch {
			case isKnown:
				pd.name, pd.protocol = kp.name, kp.protocol
				pd.comment = fmt.Sprintf("%d published by %s; the well-known %s port", target, name, kp.what)
			case len(published) == 1:
				pd.name = key
				pd.comment = fmt.Sprintf("%d published by %s", target, name)
			default:
				pd.name = key + "-" + strconv.Itoa(target)
				pd.comment = fmt.Sprintf("%d published by %s", target, name)
			}
			if pc.Protocol == "udp" {
				pd.protocol = "tcp"
				pd.comment += "; udp is forwarded like tcp (PRD 010)"
			}
			if usedPorts[pd.name] {
				pd.name = key + "-" + pd.name
			}
			pd.name = uniqueIdent(pd.name, usedPorts)
			if pd.protocol == "http" {
				pd.comment += "; http, so the env gets a preview URL"
			}
			d.ports = append(d.ports, pd)
			sd.ports = append(sd.ports, portMapping{target, pd.name})
		}

		// Stage, readiness and data (FR-6, FR-7).
		if known != nil {
			sd.stage = "infra"
			sd.stageC = "known image " + svc.Image
			sd.ready = "cmd = " + tomlString(known.ready)
			sd.readyC = "runs inside the container"
			sd.readyS = "cmd"
			dd, ok := dataFor(d, cp, name, key, svc, known, sd.ports, usedData)
			if ok {
				sd.data, sd.fork = dd.name, dd.fork
				d.data = append(d.data, dd)
				if !known.cache {
					d.dbData = append(d.dbData, dd.name)
				}
			}
		} else {
			sd.stageC = "no known infra image, so it is app code"
			if svc.Build != nil {
				sd.stageC = "built from source, so it is app code"
			}
			if hp := firstHTTPPort(d, sd.ports); hp != "" {
				sd.ready = `http = "/"`
				sd.readyC = "guessed; set the path your health check answers on"
				sd.readyS = "http"
				d.notes = append(d.notes, fmt.Sprintf("%s: readiness guessed as http \"/\" on port %s; check it", name, hp))
			} else {
				sd.trailer = append(sd.trailer, `# TODO spwn init: no published http port and no known image; add ready = { log = "listening" } or ready = { cmd = "..." }`)
				why := "no published port"
				if len(sd.ports) > 0 {
					why = "no http port"
				}
				d.notes = append(d.notes, fmt.Sprintf("%s: %s and unknown image; no readiness check", name, why))
			}
		}

		// Secrets (edge case): nothing is copied; say what the user has to wire up.
		if todo := secretsTodo(name, svc, known); todo != "" {
			sd.trailer = append(sd.trailer, "# TODO secrets: "+todo)
			d.notes = append(d.notes, name+": "+todo)
		}
		d.services = append(d.services, sd)
	}
	if len(d.dbData) > 0 {
		d.notes = append(d.notes, "add [snapshots.seeded] and a provision hook for migrations (commented examples included)")
	}
	if goos == "darwin" && len(d.data) > 0 {
		d.notes = append(d.notes, "on macOS, Docker Desktop's file sharing slows a containerized database somewhat; forks still clone its data on APFS")
	}
	return d
}

func (s *serviceDecl) hasPort(container int) bool {
	for _, pm := range s.ports {
		if pm.container == container {
			return true
		}
	}
	return false
}

// publishedPorts returns the ports a service publishes to the host, in file order.
func publishedPorts(svc types.ServiceConfig) []types.ServicePortConfig {
	var out []types.ServicePortConfig
	for _, pc := range svc.Ports {
		if pc.Published == "" || pc.Target == 0 {
			continue
		}
		out = append(out, pc)
	}
	return out
}

func firstHTTPPort(d *draft, ports []portMapping) string {
	for _, pm := range ports {
		for _, pd := range d.ports {
			if pd.name == pm.name && pd.protocol == "http" {
				return pd.name
			}
		}
	}
	return ""
}

// dataFor drafts the [data.*] entry of a known infra service from the Compose volume on its data directory.
func dataFor(d *draft, cp *composeProject, name, key string, svc types.ServiceConfig, known *knownImage, ports []portMapping, used map[string]bool) (dataDecl, bool) {
	var vol *types.ServiceVolumeConfig
	for i := range svc.Volumes {
		v := &svc.Volumes[i]
		if (v.Type == types.VolumeTypeVolume || v.Type == types.VolumeTypeBind) && matchesDataDir(v.Target, known.dataDir) {
			vol = v
			break
		}
	}
	if vol == nil {
		d.notes = append(d.notes, fmt.Sprintf("%s: no Compose volume on %s, so there is no data to fork; add a volume there and a [data.*] entry to fork its state", name, known.dataDir))
		return dataDecl{}, false
	}
	dd := dataDecl{service: key, mount: strings.TrimSuffix(vol.Target, "/")}
	base := key + "data"
	if known.kind == "postgres" && (key == "postgres" || key == "postgresql" || key == "pg") {
		base = "pgdata"
	}
	dd.name = uniqueIdent(base, used)
	if vol.Type == types.VolumeTypeBind {
		dd.mountC = fmt.Sprintf("Compose bind mount %s; under spwn the data lives in the env's own directory and that path is no longer used", vol.Source)
		d.notes = append(d.notes, fmt.Sprintf("%s: data was a bind mount of %s; spwn keeps each env's copy in its state directory and no longer uses that path", name, vol.Source))
	} else {
		dd.mountC = fmt.Sprintf("Compose volume %q", vol.Source)
	}
	if known.cache {
		dd.fork, dd.forkC = "empty", "a cache: forks start cold and warm up on their own"
	} else {
		dd.fork, dd.forkC = "auto", "snapshot on ZFS or btrfs, else a copy-on-write clone; every fork starts with the parent's rows"
	}
	if known.kind == "postgres" {
		if pgPort := portNamed(d, ports, 5432); pgPort != "" {
			dd.url, dd.urlC = postgresURL(cp, name, pgPort, d)
		}
	}
	return dd, true
}

func portNamed(d *draft, ports []portMapping, container int) string {
	for _, pm := range ports {
		if pm.container == container {
			return pm.name
		}
	}
	return ""
}

// postgresURL builds the connection string from POSTGRES_* in the Compose file (FR-6). A password that is not
// stated literally in the file (env_file, ${…}) is not copied.
func postgresURL(cp *composeProject, name, port string, d *draft) (url, comment string) {
	user := "postgres"
	if u, ok := envValue(cp, name, "POSTGRES_USER"); ok && u != "" {
		user = u
	}
	db := user
	if v, ok := envValue(cp, name, "POSTGRES_DB"); ok && v != "" {
		db = v
	}
	auth := user
	comment = "from POSTGRES_* in the Compose file"
	if pass, ok := cp.literalEnv(name, "POSTGRES_PASSWORD"); ok && pass != "" {
		auth += ":" + pass
	} else if _, set := cp.project.Services[name].Environment["POSTGRES_PASSWORD"]; set || hasEnvFile(cp.project.Services[name]) {
		comment = "TODO secrets: POSTGRES_PASSWORD is not stated literally in the Compose file and was not copied; add it here or through [secrets]"
		d.notes = append(d.notes, name+": POSTGRES_PASSWORD comes from the environment or an env_file and was not copied into url")
	}
	return fmt.Sprintf("postgres://%s@127.0.0.1:{{ ports.%s }}/%s?sslmode=disable", auth, port, db), comment
}

// envValue returns a service's interpolated environment value; unlike literalEnv it accepts interpolated values,
// for names that are not credentials.
func envValue(cp *composeProject, service, key string) (string, bool) {
	v, ok := cp.project.Services[service].Environment[key]
	if !ok || v == nil {
		return "", false
	}
	return *v, true
}

func hasEnvFile(svc types.ServiceConfig) bool {
	return len(svc.EnvFiles) > 0
}

// secretsTodo names the credentials a service's Compose definition carries that the draft did not copy.
func secretsTodo(name string, svc types.ServiceConfig, known *knownImage) string {
	vars := map[string]bool{}
	for k := range svc.Environment {
		if known != nil && known.kind == "postgres" && k == "POSTGRES_PASSWORD" {
			continue // referenced by url
		}
		if secretLike(k) {
			vars[k] = true
		}
	}
	var parts []string
	if len(vars) > 0 {
		parts = append(parts, strings.Join(sortedStrings(vars), ", "))
	}
	for _, ef := range svc.EnvFiles {
		parts = append(parts, "env_file "+filepath.ToSlash(ef.Path))
	}
	if len(parts) == 0 {
		return ""
	}
	verb, pronoun := "is", "it"
	if len(vars) > 1 || len(parts) > 1 {
		verb, pronoun = "are", "them"
	}
	return fmt.Sprintf("%s %s not copied; declare %s in [secrets] and set secrets = true on the service", strings.Join(parts, " and "), verb, pronoun)
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ident makes a Compose name a valid spwn table key.
func ident(s string) string {
	s = nonIdent.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "svc"
	}
	if c := s[0]; c >= '0' && c <= '9' || c == '-' {
		s = "s-" + s
	}
	return s
}

func uniqueIdent(base string, used map[string]bool) string {
	name := base
	for i := 2; used[name]; i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	used[name] = true
	return name
}

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

// spwnName lower-cases a Compose project or directory name to spwn's name rule (FR-3).
func spwnName(s string) string {
	s = nonName.ReplaceAllString(strings.ToLower(s), "-")
	return strings.Trim(s, "-")
}
