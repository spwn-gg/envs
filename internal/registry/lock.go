package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Lock is one repo's env lock (PRD 013 FR-3): who holds a slot and who waits for one. A repo is a project name,
// the same scope as [limits].max_envs. The record is one file, so a release and the next grant are one atomic write
// (NFR-3). Only the daemon writes it.
type Lock struct {
	Project string `json:"project"`
	// Active is the cap the last acquire saw in spwn.toml ([limits].active); grants never exceed it.
	Active int `json:"active"`
	// LockIdle is the [limits].lock_idle the last acquire saw; leases granted from the queue use it.
	LockIdle time.Duration `json:"lock_idle,omitempty"`
	Holders  []LockHolder  `json:"holders,omitempty"`
	// Queue is FIFO: the head is granted the next free slot.
	Queue []LockWaiter `json:"queue,omitempty"`
	// Lost records envs whose lock was taken from them (lease expired, forced, session ended) until they ask again,
	// so their next call can say who holds it now (FR-6).
	Lost      []LockLoss `json:"lost,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// LockHolder is an env holding a slot. It holds it while any MCP session is open or its lease runs (FR-6).
type LockHolder struct {
	EnvID string    `json:"env_id"`
	Slug  string    `json:"slug"`
	Since time.Time `json:"since"`
	// LastActive is the last verb, MCP call, hook run or proxy request on the env or its forks.
	LastActive time.Time `json:"last_active"`
	// LeaseExpires ends a CLI-held lock after LockIdle of silence; zero when only MCP sessions hold it.
	LeaseExpires time.Time `json:"lease_expires,omitempty"`
	// LockIdle is [limits].lock_idle when the lock was taken, so renewals need no spec.
	LockIdle time.Duration `json:"lock_idle"`
	// Sessions are the MCP servers holding the lock.
	Sessions []LockSession `json:"sessions,omitempty"`
}

// LockSession is an MCP server holding a lock, identified by its process so a restarted daemon can tell whether its
// transport is gone (NFR-3).
type LockSession struct {
	ID        string    `json:"id"`
	PID       int       `json:"pid"`
	StartTime time.Time `json:"start_time"`
}

// LockWaiter is an env queued for a slot.
type LockWaiter struct {
	EnvID       string    `json:"env_id"`
	Slug        string    `json:"slug"`
	RequestedAt time.Time `json:"requested_at"`
	// Failed marks a waiter whose resume failed: it keeps its place but is skipped until it asks again.
	Failed bool `json:"failed,omitempty"`
}

// LockLoss records why an env lost its lock and to whom.
type LockLoss struct {
	EnvID  string    `json:"env_id"`
	Reason string    `json:"reason"`
	By     string    `json:"by,omitempty"` // slug of the env that got the slot, if any
	At     time.Time `json:"at"`
}

// Empty reports whether the lock records nothing worth keeping.
func (l *Lock) Empty() bool {
	return len(l.Holders) == 0 && len(l.Queue) == 0 && len(l.Lost) == 0
}

// LockIdleOr returns LockIdle, or 30 minutes when none was recorded.
func (l *Lock) LockIdleOr() time.Duration {
	if l.LockIdle > 0 {
		return l.LockIdle
	}
	return 30 * time.Minute
}

// Holder returns the holder record for envID, or nil.
func (l *Lock) Holder(envID string) *LockHolder {
	for i := range l.Holders {
		if l.Holders[i].EnvID == envID {
			return &l.Holders[i]
		}
	}
	return nil
}

// Position returns envID's 1-based place in the queue, or 0 when it is not queued.
func (l *Lock) Position(envID string) int {
	for i, w := range l.Queue {
		if w.EnvID == envID {
			return i + 1
		}
	}
	return 0
}

// Loss returns why envID lost its lock, or nil.
func (l *Lock) Loss(envID string) *LockLoss {
	for i := range l.Lost {
		if l.Lost[i].EnvID == envID {
			return &l.Lost[i]
		}
	}
	return nil
}

// Clone deep-copies the lock.
func (l *Lock) Clone() *Lock {
	cp := *l
	cp.Holders = make([]LockHolder, len(l.Holders))
	for i, h := range l.Holders {
		h.Sessions = append([]LockSession(nil), h.Sessions...)
		cp.Holders[i] = h
	}
	cp.Queue = append([]LockWaiter(nil), l.Queue...)
	cp.Lost = append([]LockLoss(nil), l.Lost...)
	return &cp
}

func (s *FileStore) locksDir() string { return filepath.Join(s.dir, "locks") }

func (s *FileStore) lockPath(project string) string {
	sum := sha256.Sum256([]byte(project))
	return filepath.Join(s.locksDir(), hex.EncodeToString(sum[:16])+".json")
}

// GetLock returns the lock of project; a project without one gets an empty lock.
func (s *FileStore) GetLock(ctx context.Context, project string) (*Lock, error) {
	b, err := os.ReadFile(s.lockPath(project))
	if errors.Is(err, fs.ErrNotExist) {
		return &Lock{Project: project}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading lock of %s: %w", project, err)
	}
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("decoding lock of %s: %w", project, err)
	}
	l.Project = project
	return &l, nil
}

// PutLock writes a project's lock atomically; an empty lock removes the file.
func (s *FileStore) PutLock(ctx context.Context, l *Lock) error {
	if l == nil || l.Project == "" {
		return errors.New("writing lock: no project")
	}
	p := s.lockPath(l.Project)
	if l.Empty() {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing lock of %s: %w", l.Project, err)
		}
		return syncDir(s.locksDir())
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding lock of %s: %w", l.Project, err)
	}
	if err := writeAtomic(p, append(b, '\n')); err != nil {
		return fmt.Errorf("writing lock of %s: %w", l.Project, err)
	}
	return nil
}

// ListLocks returns every recorded lock, sorted by project.
func (s *FileStore) ListLocks(ctx context.Context) ([]*Lock, error) {
	des, err := os.ReadDir(s.locksDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing locks: %w", err)
	}
	var out []*Lock
	for _, de := range des {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.locksDir(), name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading lock %s: %w", name, err)
		}
		var l Lock
		if err := json.Unmarshal(b, &l); err != nil {
			return nil, fmt.Errorf("decoding lock %s: %w", name, err)
		}
		out = append(out, &l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Project < out[j].Project })
	return out, nil
}
