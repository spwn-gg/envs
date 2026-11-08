package client

import (
	"context"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Options configures Dial.
type Options struct {
	SocketPath string
	// AutoStart launches the daemon when the socket is absent.
	AutoStart bool
}

// Client talks to one daemon.
type Client struct {
	opts Options
}

// Dial connects to the daemon, starting it first when opts.AutoStart is set.
func Dial(ctx context.Context, opts Options) (*Client, error) {
	return nil, spwnerr.NotImplemented("client.Dial")
}

// Do sends req and returns the response.
func (c *Client) Do(ctx context.Context, req api.Request) (*api.Response, error) {
	return nil, spwnerr.NotImplemented("client.Do")
}

// Stream attaches to job id and returns its events until it finishes or ctx
// is done.
func (c *Client) Stream(ctx context.Context, jobID string) (<-chan api.JobEvent, error) {
	return nil, spwnerr.NotImplemented("client.Stream")
}

// Close releases the connection.
func (c *Client) Close() error {
	return spwnerr.NotImplemented("client.Close")
}
