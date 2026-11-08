package ports

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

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

// Allocator finds free blocks for new envs.
type Allocator struct {
	rng  Range
	size int
}

// New returns an Allocator over rng that hands out blocks of size ports.
func New(rng Range, size int) *Allocator {
	return &Allocator{rng: rng, size: size}
}

// Allocate chooses a block for envID, avoiding the blocks in taken and any
// port that is already bound on 127.0.0.1.
func (a *Allocator) Allocate(ctx context.Context, envID string, taken []Block) (Block, error) {
	return Block{}, spwnerr.NotImplemented("ports.Allocate")
}
