package paths

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Dirs
		wantErr bool
	}{
		{
			name: "home fallbacks",
			env:  map[string]string{"HOME": "/home/u"},
			want: Dirs{
				Config: "/home/u/.config/spwn", State: "/home/u/.local/state/spwn", Runtime: "/home/u/.local/state/spwn",
				DataRoot: "/home/u/.local/state/spwn/data", WorktreeRoot: "/home/u/.local/state/spwn/worktrees",
				Socket: "/home/u/.local/state/spwn/daemon.sock",
			},
		},
		{
			name: "xdg set",
			env: map[string]string{
				"HOME": "/home/u", "XDG_CONFIG_HOME": "/c", "XDG_STATE_HOME": "/s", "XDG_RUNTIME_DIR": "/run/user/1",
			},
			want: Dirs{
				Config: "/c/spwn", State: "/s/spwn", Runtime: "/run/user/1/spwn",
				DataRoot: "/s/spwn/data", WorktreeRoot: "/s/spwn/worktrees", Socket: "/run/user/1/spwn/daemon.sock",
			},
		},
		{
			name: "relative xdg ignored",
			env:  map[string]string{"HOME": "/h", "XDG_STATE_HOME": "rel"},
			want: Dirs{
				Config: "/h/.config/spwn", State: "/h/.local/state/spwn", Runtime: "/h/.local/state/spwn",
				DataRoot: "/h/.local/state/spwn/data", WorktreeRoot: "/h/.local/state/spwn/worktrees",
				Socket: "/h/.local/state/spwn/daemon.sock",
			},
		},
		{name: "no home", env: map[string]string{}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(envFunc(tt.env))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestLoadUserConfig(t *testing.T) {
	tests := []struct {
		name    string
		file    string // "" means absent
		want    UserConfig
		wantErr string
	}{
		{name: "absent", want: UserConfig{PortLow: 41000, PortHigh: 49999, ProxyListen: 8642, NetworkPool: netip.MustParsePrefix("172.28.0.0/14")}},
		{
			name: "all keys",
			file: "port_range = \"20000-20099\"\ndata_root = \"/data\"\nworktree_root = \"/wt\"\nproxy_listen = 9000\ntelemetry = true\nnetwork_pool = \"10.250.0.0/16\"\n",
			want: UserConfig{PortLow: 20000, PortHigh: 20099, DataRoot: "/data", WorktreeRoot: "/wt", ProxyListen: 9000, Telemetry: true,
				NetworkPool: netip.MustParsePrefix("10.250.0.0/16")},
		},
		{name: "network_pool too small", file: "network_pool = \"10.0.0.0/25\"\n", wantErr: "network_pool"},
		{name: "network_pool not masked", file: "network_pool = \"10.0.0.1/16\"\n", wantErr: "network_pool"},
		{name: "network_pool ipv6", file: "network_pool = \"fd00::/48\"\n", wantErr: "network_pool"},
		{name: "bad range", file: "port_range = \"9-1\"\n", wantErr: "port_range"},
		{name: "relative data_root", file: "data_root = \"data\"\n", wantErr: "absolute"},
		{name: "unknown key", file: "colour = \"blue\"\n", wantErr: "colour"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Dirs{Config: t.TempDir()}
			if tt.file != "" {
				if err := os.WriteFile(filepath.Join(d.Config, "config.toml"), []byte(tt.file), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := LoadUserConfig(d)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

func TestWithUserConfig(t *testing.T) {
	d := Dirs{DataRoot: "/a", WorktreeRoot: "/b"}
	if got := d.WithUserConfig(UserConfig{}); got != d {
		t.Fatalf("empty overrides changed dirs: %+v", got)
	}
	got := d.WithUserConfig(UserConfig{DataRoot: "/x", WorktreeRoot: "/y"})
	if got.DataRoot != "/x" || got.WorktreeRoot != "/y" {
		t.Fatalf("overrides not applied: %+v", got)
	}
}
