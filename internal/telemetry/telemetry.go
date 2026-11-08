package telemetry

import "context"

// Event is a counter name.
type Event string

// Counted events.
const (
	EventUp      Event = "up"
	EventFork    Event = "fork"
	EventReset   Event = "reset"
	EventMCPCall Event = "mcp_call"
)

// Sink receives events. Implementations must be non-blocking and must not
// return errors that callers would propagate.
type Sink interface {
	Record(ctx context.Context, e Event)
}

// Noop discards every event. It is the default Sink.
type Noop struct{}

// Record implements Sink.
func (Noop) Record(ctx context.Context, e Event) {}

var _ Sink = Noop{}
