package portstest

import (
	"net"
	"strconv"
	"testing"
)

// TestReserveSkipsHeldSlice: a slice whose claim port another process holds is skipped, the claim port of the slice
// handed out is held from then on, and every call in a process returns the same range.
func TestReserveSkipsHeldSlice(t *testing.T) {
	// Stand in for another test process: hold the first free claim port before this process reserves.
	var held net.Listener
	heldBase := 0
	for base := firstBase; base <= lastBase; base += sliceSize {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(base)))
		if err == nil {
			held, heldBase = ln, base
			break
		}
	}
	if held == nil {
		t.Skip("every claim port is busy on this machine")
	}
	defer held.Close()

	r := Reserve(t)
	if r.Low <= heldBase {
		t.Fatalf("Reserve = %d-%d, inside or before the held slice at %d", r.Low, r.High, heldBase)
	}
	if (r.Low-1)%sliceSize != 0 || r.High != r.Low+sliceSize-2 || r.High > lastBase+sliceSize-1 {
		t.Fatalf("Reserve = %d-%d, not a %d-port slice minus its claim port", r.Low, r.High, sliceSize)
	}
	if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Low-1))); err == nil {
		ln.Close()
		t.Fatalf("claim port %d of the reserved slice is not held", r.Low-1)
	}
	if again := Reserve(t); again != r {
		t.Fatalf("second Reserve = %d-%d, want %d-%d", again.Low, again.High, r.Low, r.High)
	}
}
