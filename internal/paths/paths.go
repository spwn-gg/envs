package paths

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// Dirs is the set of directories and paths spwn uses on one machine. All
// fields are absolute paths.
type Dirs struct {
	// Config is $XDG_CONFIG_HOME/spwn, which holds config.toml.
	Config string
	// State is $XDG_STATE_HOME/spwn, which holds envs/, worktrees/ and the
	// singleton lock.
	State string
	// Runtime is $XDG_RUNTIME_DIR/spwn when available, else State.
	Runtime string
	// DataRoot holds envs/<id>/<data-name> and snapshots/<project>/<name>@<hash>.
	DataRoot string
	// WorktreeRoot is where hook-created worktrees are placed.
	WorktreeRoot string
	// Socket is the daemon's Unix socket path, under Runtime.
	Socket string
}

// Resolve computes Dirs from the environment given by getenv (usually
// os.Getenv). Nothing is created. Directory overrides from config.toml are
// applied separately with LoadUserConfig and Dirs.WithUserConfig.
func Resolve(getenv func(string) string) (Dirs, error) {
	home := getenv("HOME")
	base := func(env, fallback string) (string, error) {
		if v := getenv(env); v != "" && filepath.IsAbs(v) {
			return filepath.Clean(v), nil
		}
		if home == "" || !filepath.IsAbs(home) {
			return "", fmt.Errorf("resolving %s: neither $%s nor an absolute $HOME is set", env, env)
		}
		return filepath.Join(home, fallback), nil
	}
	cfg, err := base("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return Dirs{}, err
	}
	st, err := base("XDG_STATE_HOME", filepath.Join(".local", "state"))
	if err != nil {
		return Dirs{}, err
	}
	d := Dirs{
		Config: filepath.Join(cfg, "spwn"),
		State:  filepath.Join(st, "spwn"),
	}
	d.Runtime = d.State
	if rt := getenv("XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		d.Runtime = filepath.Join(filepath.Clean(rt), "spwn")
	}
	d.DataRoot = filepath.Join(d.State, "data")
	d.WorktreeRoot = filepath.Join(d.State, "worktrees")
	d.Socket = filepath.Join(d.Runtime, "daemon.sock")
	if len(d.Socket) > maxSocketPath {
		// Unix socket paths are limited (104 bytes on macOS); fall back to a short, per-user, deterministic path in
		// the temp dir, inside a 0700 directory the daemon creates (PRD 007 edge case).
		sum := sha256.Sum256([]byte(d.Socket))
		d.Socket = filepath.Join(os.TempDir(), "spwn-"+hex.EncodeToString(sum[:])[:12], "d.sock")
	}
	return d, nil
}

// Default user configuration values.
const (
	DefaultPortLow     = 41000
	DefaultPortHigh    = 49999
	DefaultProxyListen = 8642
	// DefaultNetworkPool is where env networks get their /24 subnets: inside Docker's own default range, so it
	// rarely collides with a LAN or VPN, with room for 1,024 env networks instead of Docker's ~30 default ones.
	DefaultNetworkPool = "172.28.0.0/14"
)

// UserConfig is the machine-wide $XDG_CONFIG_HOME/spwn/config.toml. It never
// lives in a repository.
type UserConfig struct {
	// PortLow and PortHigh bound the inclusive port range env blocks are
	// carved from.
	PortLow, PortHigh int
	// DataRoot and WorktreeRoot override the Dirs defaults when non-empty.
	DataRoot, WorktreeRoot string
	// ProxyListen is the reverse proxy's port on 127.0.0.1.
	ProxyListen int
	// Telemetry is the opt-in for anonymous counts.
	Telemetry bool
	// NetworkPool is the IPv4 range env networks take /24 subnets from.
	NetworkPool netip.Prefix
}

type userConfigFile struct {
	PortRange    string `toml:"port_range"`
	DataRoot     string `toml:"data_root"`
	WorktreeRoot string `toml:"worktree_root"`
	ProxyListen  int    `toml:"proxy_listen"`
	Telemetry    bool   `toml:"telemetry"`
	NetworkPool  string `toml:"network_pool"`
}

// LoadUserConfig reads d.Config/config.toml. A missing file yields the
// defaults; unknown keys are an error.
func LoadUserConfig(d Dirs) (UserConfig, error) {
	uc := UserConfig{PortLow: DefaultPortLow, PortHigh: DefaultPortHigh, ProxyListen: DefaultProxyListen,
		NetworkPool: netip.MustParsePrefix(DefaultNetworkPool)}
	path := filepath.Join(d.Config, "config.toml")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return uc, nil
	}
	if err != nil {
		return uc, fmt.Errorf("reading %s: %w", path, err)
	}
	var f userConfigFile
	dec := toml.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			keys := make([]string, 0, len(strict.Errors))
			for _, e := range strict.Errors {
				keys = append(keys, strings.Join(e.Key(), "."))
			}
			return uc, fmt.Errorf("parsing %s: unknown keys: %s", path, strings.Join(keys, ", "))
		}
		return uc, fmt.Errorf("parsing %s: %w", path, err)
	}
	if f.PortRange != "" {
		lo, hi, err := parseRange(f.PortRange)
		if err != nil {
			return uc, fmt.Errorf("parsing %s: port_range: %w", path, err)
		}
		uc.PortLow, uc.PortHigh = lo, hi
	}
	if f.NetworkPool != "" {
		p, err := netip.ParsePrefix(f.NetworkPool)
		if err != nil || !p.Addr().Is4() || p.Bits() > 24 || p.Masked() != p {
			return uc, fmt.Errorf("parsing %s: network_pool %q must be an IPv4 range of /24 or larger, like %q",
				path, f.NetworkPool, DefaultNetworkPool)
		}
		uc.NetworkPool = p
	}
	if f.ProxyListen != 0 {
		if f.ProxyListen < 1 || f.ProxyListen > 65535 {
			return uc, fmt.Errorf("parsing %s: proxy_listen %d is not a port", path, f.ProxyListen)
		}
		uc.ProxyListen = f.ProxyListen
	}
	overrides := []struct {
		key string
		val string
		dst *string
	}{
		{"data_root", f.DataRoot, &uc.DataRoot},
		{"worktree_root", f.WorktreeRoot, &uc.WorktreeRoot},
	}
	for _, o := range overrides {
		if o.val == "" {
			continue
		}
		if !filepath.IsAbs(o.val) {
			return uc, fmt.Errorf("parsing %s: %s %q must be an absolute path", path, o.key, o.val)
		}
		*o.dst = filepath.Clean(o.val)
	}
	uc.Telemetry = f.Telemetry
	return uc, nil
}

// WithUserConfig returns d with uc's directory overrides applied.
func (d Dirs) WithUserConfig(uc UserConfig) Dirs {
	if uc.DataRoot != "" {
		d.DataRoot = uc.DataRoot
	}
	if uc.WorktreeRoot != "" {
		d.WorktreeRoot = uc.WorktreeRoot
	}
	return d
}

func parseRange(s string) (int, int, error) {
	lo, hi, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not LOW-HIGH", s)
	}
	l, err1 := strconv.Atoi(strings.TrimSpace(lo))
	h, err2 := strconv.Atoi(strings.TrimSpace(hi))
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("%q is not LOW-HIGH", s)
	}
	if l < 1024 || h > 65535 || l > h {
		return 0, 0, fmt.Errorf("%q must satisfy 1024 <= LOW <= HIGH <= 65535", s)
	}
	return l, h, nil
}

// maxSocketPath keeps socket paths under the smallest platform limit (macOS sun_path is 104 bytes).
const maxSocketPath = 100
