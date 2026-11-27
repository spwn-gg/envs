// Package scaffold implements `spwn init` (R13, PRD 011): it drafts a spwn.toml from the repository's Compose
// file, or a minimal one when there is none. Draft is pure apart from reading the Compose files: it runs no docker
// command, makes no network call and writes nothing; the CLI writes the result.
//
// The draft is Compose-shaped (PRD 014): the Compose file comes in through include, every Compose service appears by
// its own name and gets a [services.<name>] table that names its published ports, adds a readiness check for known
// infrastructure images and says what could not be inferred; a Compose named volume on a database's data directory
// gets a [volumes.<name>] table with fork settings.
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
	Name string `json:"name"`
	// Known is the kind of infrastructure image spwn init recognised (postgres, redis, ...); "" for app code.
	Known       string   `json:"known,omitempty"`
	Ports       []string `json:"ports,omitempty"`
	Volume      string   `json:"volume,omitempty"`
	Fork        string   `json:"fork,omitempty"`
	Healthcheck string   `json:"healthcheck,omitempty"`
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
	if _, diags, err := config.LoadBytes(ctx, filepath.Join(dir, config.FileName), toml, config.LoadOptions{Environ: env}); err != nil {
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
	services []serviceDecl
	volumes  []volumeDecl
	// dbVolumes names the volumes of databases, for the commented snapshot example.
	dbVolumes []string
	notes     []string
}

type portDecl struct {
	name      string
	container int
	protocol  string
	comment   string
}

type serviceDecl struct {
	name  string
	known string // the recognised image kind, "" for app code
	ports []portDecl
	// volume is the spwn volume this service's data lives in; mount is set when the draft has to declare the mount
	// itself (a Compose bind mount), with mountC the comment on that line.
	volume, mount, mountC string
	fork                  string
	healthcheck           string // rendered inline table body, e.g. `cmd = "pg_isready -h 127.0.0.1"`
	healthC               string // comment on the healthcheck line
	healthS               string // readiness for the summary
	trailer               []string
	headerC               string // comment on the table header
}

type volumeDecl struct {
	name    string
	headerC string
	fork    string
	forkC   string
	url     string
	urlC    string
}

func (d *draft) result(toml []byte) *Result {
	r := &Result{TOML: toml, Name: d.name, Files: d.files, Notes: d.notes}
	for _, s := range d.services {
		ss := ServiceSummary{Name: s.name, Known: s.known, Volume: s.volume, Fork: s.fork, Healthcheck: s.healthS}
		for _, p := range s.ports {
			ss.Ports = append(ss.Ports, p.name)
			r.Ports = append(r.Ports, PortSummary{Name: p.name, Container: p.container, Protocol: p.protocol, Service: s.name})
		}
		r.Services = append(r.Services, ss)
	}
	return r
}

// minimalDraft is what `spwn init` writes without a Compose file (FR-1): version, name and an example run service.
func minimalDraft(dir string) *draft {
	d := &draft{dir: dir, name: spwnName(filepath.Base(dir)), minimal: true}
	d.services = []serviceDecl{{name: "app",
		ports:   []portDecl{{name: "app", protocol: "http", comment: "http, so the env gets a preview URL; the service reads the host port from $APP_PORT"}},
		trailer: []string{`# TODO spwn init: replace run with the command that starts your app on $APP_PORT, and add a readiness check such as healthcheck = { http = "/healthz" }`}}}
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
	usedVolumes := map[string]bool{}
	for _, name := range cp.order {
		if _, disabled := p.DisabledServices[name]; disabled {
			d.notes = append(d.notes, fmt.Sprintf("%s: behind a Compose profile; starts only with spwn up --profile, as with docker compose", name))
		}
	}
	for _, name := range cp.order {
		svc, ok := p.Services[name]
		if !ok {
			continue
		}
		sd := serviceDecl{name: name}
		known := recogniseImage(svc.Image)
		if svc.Build != nil {
			known = nil
		}
		if known != nil {
			sd.known = known.kind
		}

		// Ports (FR-5). Every published port gets a name, so nothing is left to spwn's own naming.
		hostNet := svc.NetworkMode == "host"
		if hostNet && len(svc.Ports) > 0 {
			d.notes = append(d.notes, fmt.Sprintf("%s: network_mode: host; its ports cannot be remapped per env (PRD 010)", name))
		}
		published := publishedPorts(svc)
		for _, pc := range published {
			if hostNet {
				break
			}
			if strings.Contains(pc.Published, "-") {
				d.notes = append(d.notes, fmt.Sprintf("%s: port range %s cannot be remapped per env; publish each port you need on its own (PRD 010)", name, pc.Published))
				continue
			}
			target := int(pc.Target)
			if sd.hasPort(target) {
				continue
			}
			pd := portDecl{container: target, protocol: "http"}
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
				pd.name = ident(name)
				pd.comment = fmt.Sprintf("%d published by %s", target, name)
			default:
				pd.name = ident(name) + "-" + strconv.Itoa(target)
				pd.comment = fmt.Sprintf("%d published by %s", target, name)
			}
			if pc.Protocol == "udp" {
				pd.protocol = "tcp"
				pd.comment += "; udp is forwarded like tcp (PRD 010)"
			}
			if usedPorts[pd.name] {
				pd.name = ident(name) + "-" + pd.name
			}
			pd.name = uniqueIdent(pd.name, usedPorts)
			if pd.protocol == "http" {
				pd.comment += "; http, so the env gets a preview URL"
			}
			sd.ports = append(sd.ports, pd)
		}

		// Readiness and data (FR-6, FR-7).
		if known != nil {
			sd.headerC = "known image " + svc.Image
			sd.healthcheck = "cmd = " + tomlString(known.ready)
			sd.healthC = "runs inside the container"
			sd.healthS = "cmd"
			vd, ok := volumeFor(d, cp, name, &sd, svc, known, usedVolumes)
			if ok {
				sd.volume, sd.fork = vd.name, vd.fork
				d.volumes = append(d.volumes, vd)
				if !known.cache {
					d.dbVolumes = append(d.dbVolumes, vd.name)
				}
			}
		} else {
			sd.headerC = "no known infra image, so it is app code"
			if svc.Build != nil {
				sd.headerC = "built from source, so it is app code"
			}
			if hp := firstHTTPPort(sd.ports); hp != "" {
				sd.healthcheck = `http = "/"`
				sd.healthC = "guessed; set the path your health check answers on"
				sd.healthS = "http"
				d.notes = append(d.notes, fmt.Sprintf("%s: readiness guessed as http \"/\" on port %s; check it", name, hp))
			} else if svc.HealthCheck != nil && !svc.HealthCheck.Disable && len(svc.HealthCheck.Test) > 0 {
				sd.headerC += "; its Compose healthcheck is used as is"
				sd.healthS = "compose"
			} else {
				sd.trailer = append(sd.trailer, `# TODO spwn init: no published http port and no known image; add healthcheck = { log = "listening" } or healthcheck = { cmd = "..." }`)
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
	if len(d.dbVolumes) > 0 {
		d.notes = append(d.notes, "add [snapshots.seeded] and a provision hook for migrations (commented examples included)")
	}
	if goos == "darwin" && len(d.volumes) > 0 {
		d.notes = append(d.notes, "on macOS, Docker Desktop's file sharing slows a containerized database somewhat; forks still clone its data on APFS")
	}
	return d
}

func (s *serviceDecl) hasPort(container int) bool {
	for _, p := range s.ports {
		if p.container == container {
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

func firstHTTPPort(ports []portDecl) string {
	for _, p := range ports {
		if p.protocol == "http" {
			return p.name
		}
	}
	return ""
}

// volumeFor drafts the [volumes.*] entry of a known infra service from the Compose volume on its data directory: a
// named volume keeps its Compose name and owner; a bind mount becomes a spwn volume the service's table mounts
// instead.
func volumeFor(d *draft, cp *composeProject, name string, sd *serviceDecl, svc types.ServiceConfig, known *knownImage, used map[string]bool) (volumeDecl, bool) {
	var vol *types.ServiceVolumeConfig
	for i := range svc.Volumes {
		v := &svc.Volumes[i]
		if (v.Type == types.VolumeTypeVolume || v.Type == types.VolumeTypeBind) && matchesDataDir(v.Target, known.dataDir) {
			vol = v
			break
		}
	}
	if vol == nil {
		d.notes = append(d.notes, fmt.Sprintf("%s: no Compose volume on %s, so there is no data to fork; add a volume there and a [volumes.*] entry to fork its state", name, known.dataDir))
		return volumeDecl{}, false
	}
	mount := strings.TrimSuffix(vol.Target, "/")
	vd := volumeDecl{}
	if vol.Type == types.VolumeTypeBind {
		base := ident(name) + "data"
		if known.kind == "postgres" && (name == "postgres" || name == "postgresql" || name == "pg") {
			base = "pgdata"
		}
		vd.name = uniqueIdent(base, used)
		sd.mount = vd.name + ":" + mount
		sd.mountC = fmt.Sprintf("replaces the Compose bind mount %s; under spwn the data lives in the env's own directory and that path is no longer used", vol.Source)
		vd.headerC = fmt.Sprintf("the data of %s, mounted at %s", name, mount)
		d.notes = append(d.notes, fmt.Sprintf("%s: data was a bind mount of %s; spwn keeps each env's copy in its state directory and no longer uses that path", name, vol.Source))
	} else {
		if !identRE.MatchString(vol.Source) || cp.mountedByOthers(vol.Source, name) {
			d.notes = append(d.notes, fmt.Sprintf("%s: Compose volume %q cannot be forked as it is (shared or not a valid name); no [volumes.*] entry", name, vol.Source))
			return volumeDecl{}, false
		}
		vd.name = vol.Source
		used[vd.name] = true
		vd.headerC = fmt.Sprintf("Compose volume %q, mounted by %s at %s", vol.Source, name, mount)
	}
	if known.cache {
		vd.fork, vd.forkC = "empty", "a cache: forks start cold and warm up on their own"
	} else {
		vd.fork, vd.forkC = "auto", "snapshot on ZFS or btrfs, else a copy-on-write clone; every fork starts with the parent's rows"
	}
	if known.kind == "postgres" {
		if pgPort := portNamed(sd.ports, 5432); pgPort != "" {
			vd.url, vd.urlC = postgresURL(cp, name, pgPort, d)
		}
	}
	return vd, true
}

func portNamed(ports []portDecl, container int) string {
	for _, p := range ports {
		if p.container == container {
			return p.name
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
		comment = "TODO secrets: POSTGRES_PASSWORD is not stated literally in the Compose file and was not copied; add it here or through [secrets.*]"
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
	return fmt.Sprintf("%s %s not copied; declare %s as [secrets.<NAME>] and list %s in this service's secrets", strings.Join(parts, " and "), verb, pronoun, pronoun)
}

var (
	nonIdent = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	identRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// ident makes a Compose name a valid spwn port or volume name.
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
