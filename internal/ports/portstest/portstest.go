// Package portstest reserves a slice of ports for one test process.
//
// Test processes run at the same time: go test runs packages in parallel, and repeated or overlapping invocations
// share the machine. The allocator's bind probe cannot close the window between probing a port and a host process
// binding it, so two processes carving env blocks from the same fixed range occasionally hand the same port to two
// services, and the second exits before it is ready. Disjoint slices per process remove the overlap.
package portstest

import (
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/spwn-gg/envs/internal/ports"
)

// Slices are sliceSize ports wide from firstBase up to lastBase, below the ephemeral ranges of Linux (32768+) and
// macOS (49152+) and well clear of the product default (41000-49999) a real daemon on the machine may use.
const (
	firstBase = 20000
	lastBase  = 31000
	sliceSize = 1000
)

// The process-wide reservation: the claim listener stays open for the rest of the process on purpose, since it is
// what tells other processes the slice is taken. (Package-level state is otherwise avoided; a reservation is per
// process by nature.)
var (
	once  sync.Once
	claim net.Listener
	rng   ports.Range
	err   error
)

// Reserve returns this process's port range. The first call binds 127.0.0.1:<base> of the first slice whose claim
// port is free and keeps that listener for the rest of the process, so another process skips the slice; later
// calls return the same range. The range excludes the claim port.
func Reserve(t testing.TB) ports.Range {
	t.Helper()
	once.Do(reserve)
	if err != nil {
		t.Fatalf("portstest: %v", err)
	}
	return rng
}

// String formats r as config.yaml's port_range expects it.
func String(r ports.Range) string {
	return fmt.Sprintf("%d-%d", r.Low, r.High)
}

func reserve() {
	for base := firstBase; base <= lastBase; base += sliceSize {
		ln, e := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(base)))
		if e != nil {
			continue
		}
		claim = ln
		rng = ports.Range{Low: base + 1, High: base + sliceSize - 1}
		return
	}
	err = fmt.Errorf("no free port slice between %d and %d: every claim port is held by another process",
		firstBase, lastBase+sliceSize-1)
}
