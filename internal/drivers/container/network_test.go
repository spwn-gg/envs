package container

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/drivers/drivertest"
)

func TestEnsureNetworkSubnetFromPool(t *testing.T) {
	ctx := context.Background()
	pool := netip.MustParsePrefix("10.99.0.0/22") // four /24s
	t.Run("distinct /24s inside the pool, idempotent", func(t *testing.T) {
		f := drivertest.New()
		d := New(f).WithSubnetPool(pool)
		seen := map[netip.Prefix]string{}
		for _, name := range []string{"spwn-a", "spwn-b", "spwn-c", "spwn-d"} {
			if err := d.EnsureNetwork(ctx, nil, name, map[string]string{LabelEnv: name}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			p, ok := f.Subnet(name)
			if !ok || p.Bits() != 24 || !pool.Contains(p.Addr()) {
				t.Fatalf("%s got subnet %v, want a /24 in %s", name, p, pool)
			}
			if other, dup := seen[p]; dup {
				t.Fatalf("%s and %s share %s", name, other, p)
			}
			seen[p] = name
		}
		before, _ := f.Subnet("spwn-a")
		if err := d.EnsureNetwork(ctx, nil, "spwn-a", nil); err != nil {
			t.Fatal(err)
		}
		if after, _ := f.Subnet("spwn-a"); after != before {
			t.Errorf("second EnsureNetwork changed the subnet %s -> %s", before, after)
		}
		err := d.EnsureNetwork(ctx, nil, "spwn-e", nil)
		if err == nil || !strings.Contains(err.Error(), "no free /24 left in the network pool 10.99.0.0/22") {
			t.Errorf("fifth network: %v, want the pool exhausted", err)
		}
	})
	t.Run("skips subnets other networks use", func(t *testing.T) {
		f := drivertest.New()
		f.AddNetwork("users-vpn", "10.99.0.0/23") // covers two of the four
		d := New(f).WithSubnetPool(pool)
		for _, name := range []string{"spwn-a", "spwn-b"} {
			if err := d.EnsureNetwork(ctx, nil, name, nil); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if p, _ := f.Subnet(name); p.Overlaps(netip.MustParsePrefix("10.99.0.0/23")) {
				t.Errorf("%s got %s, which overlaps the user's network", name, p)
			}
		}
	})
	t.Run("no pool leaves subnets to docker", func(t *testing.T) {
		f := drivertest.New()
		if err := New(f).EnsureNetwork(ctx, nil, "spwn-a", nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.Subnet("spwn-a"); ok {
			t.Errorf("a subnet was chosen with no pool")
		}
	})
}

func TestSubnetCandidates(t *testing.T) {
	pool := netip.MustParsePrefix("172.28.0.0/14")
	c := subnetCandidates(pool, "spwn-k3f9")
	if len(c) != 1024 {
		t.Fatalf("%d candidates, want 1024", len(c))
	}
	seen := map[netip.Prefix]bool{}
	for _, p := range c {
		if seen[p] || !pool.Contains(p.Addr()) || p.Bits() != 24 {
			t.Fatalf("bad candidate %s", p)
		}
		seen[p] = true
	}
	if subnetCandidates(pool, "spwn-k3f9")[0] != c[0] {
		t.Errorf("start is not deterministic")
	}
}
