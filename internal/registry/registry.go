package registry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// State is an environment's lifecycle state.
type State string

// Lifecycle states. The main path is Allocating → Creating → Provisioning →
// Starting → Running; Degraded, Stopped, Failed and Destroying are side states.
const (
	StateAllocating   State = "allocating"
	StateCreating     State = "creating"
	StateProvisioning State = "provisioning"
	StateStarting     State = "starting"
	StateRunning      State = "running"
	StateDegraded     State = "degraded"
	StateStopped      State = "stopped"
	StateFailed       State = "failed"
	StateDestroying   State = "destroying"
)

// StoppedLock is the StoppedReason of a parked env: stopped by the env lock, data, ports and URL kept (PRD 013).
const StoppedLock = "lock"

// Parked reports whether env is parked by the env lock.
func (e *Env) Parked() bool { return e.State == StateStopped && e.StoppedReason == StoppedLock }

// ErrNotFound is returned (wrapped) by Get when no record exists for an id.
var ErrNotFound = errors.New("env not found")

// ServiceRecord is what the registry remembers about one service so another
// process (down, status, a restarted daemon) can find, check or stop it.
type ServiceRecord struct {
	// PID is the service's process; PGID its group (equal for process
	// drivers). Zero for containers.
	PID  int `json:"pid,omitempty"`
	PGID int `json:"pgid,omitempty"`
	// StartTime identifies the process together with PID; a pid reuse
	// mismatches here.
	StartTime time.Time `json:"start_time,omitempty"`
	// ContainerID is set for container and compose drivers.
	ContainerID string `json:"container_id,omitempty"`
	// State is the driver's last reported state (drivers.ServiceState).
	State string `json:"state,omitempty"`
	// Restarts counts restarts since the env was last brought up.
	Restarts int `json:"restarts,omitempty"`
	// Ready is set once the service's readiness checks passed.
	Ready bool `json:"ready,omitempty"`
}

// DataRecord is where one data entry of an env lives.
type DataRecord struct {
	Path string `json:"path"`
	// Backend is the data/fs kind that copies it.
	Backend string `json:"backend"`
	// Shared is set when the path belongs to the parent (fork = "shared"); the child never destroys it.
	Shared bool `json:"shared,omitempty"`
}

// Process identifies a spwn process that owns an env, such as a foreground
// `spwn up`, by pid and start time.
type Process struct {
	PID       int       `json:"pid"`
	StartTime time.Time `json:"start_time"`
}

// Env is one environment record.
type Env struct {
	ID        string         `json:"id"`
	Slug      string         `json:"slug"`
	Project   string         `json:"project"`
	Worktree  string         `json:"worktree"`
	Parent    string         `json:"parent,omitempty"`
	Children  []string       `json:"children,omitempty"`
	State     State          `json:"state"`
	PortBase  int            `json:"port_base"`
	PortCount int            `json:"port_count"`
	Ports     map[string]int `json:"ports"`
	// DataRoot is the env's data root (PRD 003 FR-1).
	DataRoot string `json:"data_root"`
	// Data records where each data entry lives and how it is copied.
	Data map[string]DataRecord `json:"data,omitempty"`
	// Bases names, per data entry, the snapshot it started from and resets to: a golden snapshot id, a fork point
	// "fork@<id>", or "empty" (PRD 004 FR-8, FR-12).
	Bases    map[string]string        `json:"bases,omitempty"`
	Services map[string]ServiceRecord `json:"services"`
	// StateDir is the env's state directory: <worktree>/.spwn, or <worktree>/.spwn/forks/<slug> for a
	// shared-worktree child (PRD 005 FR-7).
	StateDir string `json:"state_dir"`
	// Label is a fork's --name.
	Label string `json:"label,omitempty"`
	// ForkMode is how a child's worktree was forked: "clone" or "shared"; empty for envs made by up.
	ForkMode string `json:"fork_mode,omitempty"`
	// Branch and BranchBase are a clone-mode child's branch and the commit it started at (PRD 005 FR-13).
	Branch     string `json:"branch,omitempty"`
	BranchBase string `json:"branch_base,omitempty"`
	// Owner is the process supervising the env's services, when one is.
	Owner *Process `json:"owner,omitempty"`
	// Failure describes why the env is failed or degraded.
	Failure string `json:"failure,omitempty"`
	// StoppedReason says why a stopped env stopped; StoppedLock marks an env parked by the env lock (PRD 013 FR-2).
	StoppedReason string `json:"stopped_reason,omitempty"`
	// PendingHooks are hook points (post_fork, post_reset) that must run when a parked env next comes up, because it
	// was forked or reset while parked (PRD 013 FR-10).
	PendingHooks []string `json:"pending_hooks,omitempty"`
	// Profiles is the profile selection the env was brought up with (PRD 014 FR-20); re-up, fork and resume reuse it.
	Profiles []string `json:"profiles,omitempty"`
	// EnvFile is the absolute path of the env file written at ready and EnvFileFormat its format (PRD 016);
	// empty until the first ready.
	EnvFile       string    `json:"env_file,omitempty"`
	EnvFileFormat string    `json:"env_file_format,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Store reads and writes env records and the worktree index. Implementations
// are safe for concurrent readers; only the daemon holds a writing Store.
type Store interface {
	// Get returns the record for id, or an error wrapping ErrNotFound.
	Get(ctx context.Context, id string) (*Env, error)
	// List returns every record, oldest first.
	List(ctx context.Context) ([]*Env, error)
	// Put writes a record atomically.
	Put(ctx context.Context, env *Env) error
	// Delete removes a record and its worktree index entry. Deleting a
	// missing record is not an error.
	Delete(ctx context.Context, id string) error
	// ByWorktree returns the id of the primary env for a worktree path, or ""
	// when there is none (including an index entry whose record is gone).
	ByWorktree(ctx context.Context, path string) (string, error)
}

// Locker owns the machine-wide lock that serializes allocation now and makes
// the daemon unique later.
type Locker interface {
	// Lock blocks until the lock is held or ctx is done. The returned function
	// releases it.
	Lock(ctx context.Context) (release func() error, err error)
}

// FileStore is the on-disk Store and Locker rooted at the spwn state directory:
// envs/<id>.json, worktrees/<sha256(path)> and lock.
type FileStore struct {
	dir string
}

// Open returns a FileStore rooted at the spwn state directory dir. Nothing is
// created until the first write.
func Open(dir string) *FileStore {
	return &FileStore{dir: dir}
}

func (s *FileStore) envsDir() string      { return filepath.Join(s.dir, "envs") }
func (s *FileStore) worktreesDir() string { return filepath.Join(s.dir, "worktrees") }

func (s *FileStore) recordPath(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", fmt.Errorf("invalid env id %q", id)
	}
	return filepath.Join(s.envsDir(), id+".json"), nil
}

// Get implements Store.
func (s *FileStore) Get(ctx context.Context, id string) (*Env, error) {
	p, err := s.recordPath(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading env %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading env %s: %w", id, err)
	}
	var e Env
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("decoding env %s: %w", id, err)
	}
	return &e, nil
}

// List implements Store.
func (s *FileStore) List(ctx context.Context) ([]*Env, error) {
	entries, err := os.ReadDir(s.envsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing envs: %w", err)
	}
	var envs []*Env
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		e, err := s.Get(ctx, strings.TrimSuffix(name, ".json"))
		if errors.Is(err, ErrNotFound) {
			continue // deleted between ReadDir and Get
		}
		if err != nil {
			return nil, err
		}
		envs = append(envs, e)
	}
	sortEnvs(envs)
	return envs, nil
}

// Scan reads every record file like List, but instead of failing on a record file that cannot be read or decoded
// it returns that file's path in broken, so doctor can report it (PRD 009). envs are oldest first; broken is sorted.
func (s *FileStore) Scan(ctx context.Context) (envs []*Env, broken []string, err error) {
	entries, err := os.ReadDir(s.envsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("listing envs: %w", err)
	}
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		e, err := s.Get(ctx, strings.TrimSuffix(name, ".json"))
		if errors.Is(err, ErrNotFound) {
			continue // deleted between ReadDir and Get
		}
		if err != nil || e.ID != strings.TrimSuffix(name, ".json") {
			broken = append(broken, filepath.Join(s.envsDir(), name))
			continue
		}
		envs = append(envs, e)
	}
	sortEnvs(envs)
	sort.Strings(broken)
	return envs, broken, nil
}

func sortEnvs(envs []*Env) {
	sort.Slice(envs, func(i, j int) bool {
		if !envs[i].CreatedAt.Equal(envs[j].CreatedAt) {
			return envs[i].CreatedAt.Before(envs[j].CreatedAt)
		}
		return envs[i].ID < envs[j].ID
	})
}

// Put implements Store.
func (s *FileStore) Put(ctx context.Context, env *Env) error {
	if env == nil {
		return errors.New("writing env: nil record")
	}
	p, err := s.recordPath(env.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding env %s: %w", env.ID, err)
	}
	if err := writeAtomic(p, append(b, '\n')); err != nil {
		return fmt.Errorf("writing env %s: %w", env.ID, err)
	}
	return nil
}

// Delete implements Store.
func (s *FileStore) Delete(ctx context.Context, id string) error {
	e, err := s.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.Worktree != "" {
		cur, err := s.readIndex(e.Worktree)
		if err != nil {
			return err
		}
		if cur == id {
			if err := s.Unindex(ctx, e.Worktree); err != nil {
				return err
			}
		}
	}
	p, _ := s.recordPath(id)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("deleting env %s: %w", id, err)
	}
	return syncDir(s.envsDir())
}

// ByWorktree implements Store.
func (s *FileStore) ByWorktree(ctx context.Context, path string) (string, error) {
	id, err := s.readIndex(path)
	if err != nil || id == "" {
		return "", err
	}
	if _, err := s.Get(ctx, id); errors.Is(err, ErrNotFound) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return id, nil
}

// Index records id as the primary env of the worktree at path.
func (s *FileStore) Index(ctx context.Context, path, id string) error {
	if _, err := s.recordPath(id); err != nil {
		return err
	}
	if err := writeAtomic(s.indexPath(path), []byte(id+"\n")); err != nil {
		return fmt.Errorf("indexing worktree %s: %w", path, err)
	}
	return nil
}

// Unindex removes the worktree index entry for path. A missing entry is not an
// error.
func (s *FileStore) Unindex(ctx context.Context, path string) error {
	if err := os.Remove(s.indexPath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("unindexing worktree %s: %w", path, err)
	}
	return nil
}

// IndexEntry is one worktree index entry as stored: its key (the hex sha256 of the canonical worktree path, which
// cannot be turned back into the path) and the env id it names.
type IndexEntry struct {
	Key string
	ID  string
	// File is the entry's file on disk.
	File string
}

// IndexEntries lists every worktree index entry, sorted by key, including entries whose record is gone, for doctor
// (PRD 009 FR-8). Files in the index directory that are not entries (such as worktrees placed there) are skipped.
func (s *FileStore) IndexEntries(ctx context.Context) ([]IndexEntry, error) {
	des, err := os.ReadDir(s.worktreesDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing worktree index: %w", err)
	}
	var out []IndexEntry
	for _, de := range des {
		if !isIndexKey(de.Name()) || !de.Type().IsRegular() {
			continue
		}
		file := filepath.Join(s.worktreesDir(), de.Name())
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading worktree index entry %s: %w", de.Name(), err)
		}
		out = append(out, IndexEntry{Key: de.Name(), ID: strings.TrimSpace(string(b)), File: file})
	}
	return out, nil
}

// UnindexKey removes the worktree index entry with the given key (from IndexEntries). A missing entry is not an
// error.
func (s *FileStore) UnindexKey(ctx context.Context, key string) error {
	if !isIndexKey(key) {
		return fmt.Errorf("invalid worktree index key %q", key)
	}
	if err := os.Remove(filepath.Join(s.worktreesDir(), key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing worktree index entry %s: %w", key, err)
	}
	return nil
}

// isIndexKey reports whether name has the form of an index key: 64 lowercase hex characters.
func isIndexKey(name string) bool {
	if len(name) != sha256.Size*2 {
		return false
	}
	for _, c := range name {
		if ('0' > c || c > '9') && ('a' > c || c > 'f') {
			return false
		}
	}
	return true
}

func (s *FileStore) readIndex(path string) (string, error) {
	b, err := os.ReadFile(s.indexPath(path))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading worktree index for %s: %w", path, err)
	}
	return strings.TrimSpace(string(b)), nil
}

func (s *FileStore) indexPath(path string) string {
	sum := sha256.Sum256([]byte(CanonicalPath(path)))
	return filepath.Join(s.worktreesDir(), hex.EncodeToString(sum[:]))
}

// CanonicalPath is the form of a worktree path the index is keyed by: absolute,
// cleaned, and with symlinks resolved when the path exists (so /var and
// /private/var on macOS name the same worktree).
func CanonicalPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return filepath.Clean(path)
}

const lockPoll = 50 * time.Millisecond

// Lock implements Locker with flock(2) on <dir>/lock. Locks are per open file,
// so two Lock calls in one process contend just as two processes do.
func (s *FileStore) Lock(ctx context.Context) (func() error, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating state dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening lock: %w", err)
	}
	t := time.NewTicker(lockPoll)
	defer t.Stop()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", f.Name(), err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("waiting for lock %s: %w", f.Name(), ctx.Err())
		case <-t.C:
		}
	}
	released := false
	return func() error {
		if released {
			return nil
		}
		released = true
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}, nil
}

// writeAtomic writes b to path via a temp file in the same directory, fsync and
// rename, then fsyncs the directory.
func writeAtomic(path string, b []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(b); err != nil {
		return err
	}
	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	return nil
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewID returns a ULID for time t: 48 bits of milliseconds and 80 random bits,
// as 26 Crockford base32 characters. IDs sort by creation time.
func NewID(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	binary.BigEndian.PutUint16(b[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:6], uint32(ms))
	if _, err := rand.Read(b[6:]); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err)) // unrecoverable per crypto/rand's contract
	}
	return encodeULID(b)
}

func encodeULID(b [16]byte) string {
	// 128 bits are encoded as 26 characters of 5 bits, the first carrying 3.
	hi := binary.BigEndian.Uint64(b[0:8])
	lo := binary.BigEndian.Uint64(b[8:16])
	var out [26]byte
	for i := 25; i >= 0; i-- {
		out[i] = crockford[lo&0x1f]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out[:])
}

const slugAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

// NewSlug returns a random 4-character slug from an alphabet without the
// look-alikes l, o, 0 and 1, retrying while taken reports it in use.
func NewSlug(taken func(string) bool) string {
	for {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic(fmt.Sprintf("crypto/rand failed: %v", err))
		}
		for i := range b {
			b[i] = slugAlphabet[b[i]&0x1f]
		}
		s := string(b[:])
		if taken == nil || !taken(s) {
			return s
		}
	}
}

var (
	_ Store  = (*FileStore)(nil)
	_ Locker = (*FileStore)(nil)
)
