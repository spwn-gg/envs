package logtail

import (
	"context"
	"io"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Options selects what to tail.
type Options struct {
	// Dir is the env's .spwn/logs directory.
	Dir string
	// Services limits output to these services; empty means all.
	Services []string
	// Lines is how many trailing lines to print first.
	Lines int
	// Follow keeps reading as the files grow.
	Follow bool
	// Grep keeps only lines matching this regular expression.
	Grep string
}

// Tail writes the selected log lines to w until done or ctx is cancelled.
func Tail(ctx context.Context, opts Options, w io.Writer) error {
	return spwnerr.NotImplemented("logtail.Tail")
}
