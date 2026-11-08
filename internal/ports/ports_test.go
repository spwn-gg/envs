package ports

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
)

func free(int) bool { return true }

func busy(ports ...int) func(int) bool {
	m := map[int]bool{}
	for _, p := range ports {
		m[p] = true
	}
	return func(p int) bool { return !m[p] }
}

func TestBlock(t *testing.T) {
	b := Block{Base: 100, Size: 10}
	if b.Port(3) != 103 {
		t.Fatalf("Port(3) = %d", b.Port(3))
	}
	tests := []struct {
		o    Block
		want bool
	}{
		{Block{90, 10}, false},
		{Block{91, 10}, true},
		{Block{109, 5}, true},
		{Block{110, 10}, false},
		{Block{100, 0}, false},
	}
	for _, tt := range tests {
		if got := b.Overlaps(tt.o); got != tt.want {
			t.Errorf("Overlaps(%+v) = %v", tt.o, got)
		}
		if got := tt.o.Overlaps(b); got != tt.want {
			t.Errorf("symmetric Overlaps(%+v) = %v", tt.o, got)
		}
	}
}

func TestAllocate(t *testing.T) {
	rng := Range{Low: 41000, High: 41099} // ten blocks of 10
	ctx := context.Background()
	home := func(id string) Block {
		a := New(rng, 10)
		a.Probe = free
		b, err := a.Allocate(ctx, id, Block{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	h := home("env-a")

	tests := []struct {
		name    string
		prefer  Block
		taken   []Block
		probe   func(int) bool
		size    int
		want    Block
		wantErr error
	}{
		{name: "hash home", want: h},
		{name: "deterministic", want: home("env-a")},
		{name: "prefer kept", prefer: Block{41050, 10}, want: Block{41050, 10}},
		{name: "prefer taken falls back to home", prefer: Block{41050, 10}, taken: []Block{{41050, 10}}, want: h},
		{name: "prefer of wrong size ignored", prefer: Block{41050, 20}, want: h},
		{name: "prefer outside range ignored", prefer: Block{50000, 10}, want: h},
		{name: "prefer with busy port ignored", prefer: Block{41050, 10}, probe: busy(41055), want: h},
		{name: "home taken skips to next", taken: []Block{h}, want: next(rng, h, 10)},
		{name: "foreign listener in home skips to next", probe: busy(h.Base + 7), want: next(rng, h, 10)},
		// An unaligned block (another env's, from a different range config)
		// overlaps exactly the home block and the one after it.
		{name: "unaligned taken block", taken: []Block{{h.Base + 5, 10}}, want: skipTwo(rng, h)},
		{name: "exhausted", probe: busy(allPorts(rng)...), wantErr: ErrExhausted},
		{name: "block larger than range", size: 200, wantErr: ErrExhausted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size := tt.size
			if size == 0 {
				size = 10
			}
			a := New(rng, size)
			a.Probe = free
			if tt.probe != nil {
				a.Probe = tt.probe
			}
			got, err := a.Allocate(ctx, "env-a", tt.prefer, tt.taken)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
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

func next(rng Range, b Block, size int) Block {
	base := b.Base + size
	if base+size-1 > rng.High {
		base = rng.Low
	}
	return Block{Base: base, Size: size}
}

// skipTwo is the block two after b. An unaligned block at b.Base+5 covers b and
// the next aligned block only when the next block is b.Base+10 (not a wrap), so
// when b is the last block the expectation is the second block of the range.
func skipTwo(rng Range, b Block) Block {
	n := next(rng, b, 10)
	if n.Base != b.Base+10 {
		// b is the last block: the overlap reaches past the range, so only b
		// is blocked and the wrap target itself is free.
		return n
	}
	return next(rng, n, 10)
}

func allPorts(rng Range) []int {
	var ps []int
	for p := rng.Low; p <= rng.High; p++ {
		ps = append(ps, p)
	}
	return ps
}

func TestAllocateInvalid(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		rng  Range
		size int
	}{
		{"zero size", Range{41000, 41099}, 0},
		{"inverted range", Range{42000, 41000}, 10},
		{"range past 65535", Range{65530, 70000}, 10},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.rng, tt.size).Allocate(ctx, "x", Block{}, nil); err == nil {
				t.Fatal("Allocate succeeded")
			}
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	a := New(Range{41000, 41099}, 10)
	a.Probe = func(int) bool { return false }
	if _, err := a.Allocate(cctx, "x", Block{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Allocate = %v", err)
	}
}

// TestAllocateRealListener checks the default probe against a real socket.
func TestAllocateRealListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	// A one-block range around the held port: allocation must fail, and a
	// two-block range must pick the other block.
	base := port - port%10
	if base < 1024 || base+19 > 65535 {
		t.Skipf("ephemeral port %d too close to a range edge", port)
	}
	if bindProbe(port) {
		t.Fatalf("default probe says held port %d is free", port)
	}
	one := New(Range{base, base + 9}, 10)
	if _, err := one.Allocate(context.Background(), "x", Block{}, nil); !errors.Is(err, ErrExhausted) {
		t.Fatalf("allocated a block containing held port %d: %v", port, err)
	}
	two := New(Range{base, base + 19}, 10)
	b, err := two.Allocate(context.Background(), "x", Block{}, nil)
	if err != nil {
		// The other block may also be in use on a busy machine.
		t.Skipf("no free neighbour block: %v", err)
	}
	if b.Base != base+10 {
		t.Fatalf("got %+v, want base %s", b, strconv.Itoa(base+10))
	}
}
