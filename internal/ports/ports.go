package ports

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"strconv"
)

// ErrExhausted is returned (wrapped) when no block in the range is free.
var ErrExhausted = errors.New("port range exhausted")

// Range is the inclusive port range blocks are carved from. The default is
// 41000–49999.
type Range struct {
	Low  int
	High int
}

// Block is one env's contiguous run of ports.
type Block struct {
	// Base is the first port in the block.
	Base int
	// Size is the number of ports in the block.
	Size int
}

// Port returns the host port at offset in the block.
func (b Block) Port(offset int) int {
	return b.Base + offset
}

// Overlaps reports whether b and o share any port.
func (b Block) Overlaps(o Block) bool {
	if b.Size <= 0 || o.Size <= 0 {
		return false
	}
	return b.Base < o.Base+o.Size && o.Base < b.Base+b.Size
}

// Allocator finds free blocks for new envs.
type Allocator struct {
	rng  Range
	size int

	// Probe reports whether a port is free on this machine. The default binds
	// 127.0.0.1:port and closes the listener at once; tests replace it.
	Probe func(port int) bool
}

// New returns an Allocator over rng that hands out blocks of size ports.
func New(rng Range, size int) *Allocator {
	return &Allocator{rng: rng, size: size, Probe: bindProbe}
}

func bindProbe(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// Allocate chooses a block for envID. When prefer has this allocator's size,
// lies in the range, overlaps nothing in taken and every port in it is free,
// prefer is returned, so a re-up keeps its ports. Otherwise the search starts
// at the block fnv32(envID) mod blocks and takes the first block that overlaps
// nothing in taken and whose ports are all free, wrapping once round the range.
func (a *Allocator) Allocate(ctx context.Context, envID string, prefer Block, taken []Block) (Block, error) {
	if a.size <= 0 {
		return Block{}, fmt.Errorf("allocating ports: block size %d", a.size)
	}
	if a.rng.Low <= 0 || a.rng.High > 65535 || a.rng.Low > a.rng.High {
		return Block{}, fmt.Errorf("allocating ports: invalid range %d-%d", a.rng.Low, a.rng.High)
	}
	n := (a.rng.High - a.rng.Low + 1) / a.size
	if n == 0 {
		return Block{}, fmt.Errorf("allocating ports: a block of %d does not fit in %d-%d: %w",
			a.size, a.rng.Low, a.rng.High, ErrExhausted)
	}
	if prefer.Size == a.size && prefer.Base >= a.rng.Low && prefer.Base+prefer.Size-1 <= a.rng.High &&
		a.usable(prefer, taken) {
		return prefer, nil
	}
	h := fnv.New32a()
	h.Write([]byte(envID))
	start := int(h.Sum32() % uint32(n))
	for i := range n {
		if err := ctx.Err(); err != nil {
			return Block{}, fmt.Errorf("allocating ports: %w", err)
		}
		k := (start + i) % n
		b := Block{Base: a.rng.Low + k*a.size, Size: a.size}
		if a.usable(b, taken) {
			return b, nil
		}
	}
	return Block{}, fmt.Errorf("allocating ports: no free block of %d in %d-%d (widen port_range in config.yaml): %w",
		a.size, a.rng.Low, a.rng.High, ErrExhausted)
}

func (a *Allocator) usable(b Block, taken []Block) bool {
	for _, t := range taken {
		if b.Overlaps(t) {
			return false
		}
	}
	probe := a.Probe
	if probe == nil {
		probe = bindProbe
	}
	for off := range b.Size {
		if !probe(b.Port(off)) {
			return false
		}
	}
	return true
}
