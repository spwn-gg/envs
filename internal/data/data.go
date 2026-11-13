package data

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/hooks"
	"github.com/spwn-gg/envs/internal/osproc"
)

// Snapshot kinds.
const (
	KindGolden = "golden" // built from [snapshots.<name>], id <name>@<hash>
	KindSave   = "save"   // spwn snapshot [name], id <name>@<n>
	KindFork   = "fork"   // a fork child's base, id fork@<child-id>
)

// HooksDir is the directory inside a data root (and a snapshot) that holds provision-hook input hashes, so the
// "already migrated" markers travel with the data (PRD 003 decision).
const HooksDir = ".hooks"

// Meta is a snapshot's snapshot.json.
type Meta struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	// Entries are the data entries captured, each a directory of the same name in the snapshot.
	Entries []string `json:"entries"`
	Backend string   `json:"backend"`
	From    string   `json:"from,omitempty"`
	Hash    string   `json:"hash,omitempty"`
	Size    int64    `json:"size"`
	// Env is the env a save or fork snapshot was taken from.
	Env string `json:"env,omitempty"`
}

// ErrNotFound means a snapshot does not exist.
var ErrNotFound = errors.New("snapshot not found")

// Store keeps a project's snapshots under <root>/<project>/<id>/.
type Store struct {
	Root    string
	Project string
}

func (s Store) dir() string { return filepath.Join(s.Root, s.Project) }

// Path returns where snapshot id lives.
func (s Store) Path(id string) string { return filepath.Join(s.dir(), id) }

// Get reads a snapshot's metadata.
func (s Store) Get(id string) (Meta, error) {
	b, err := os.ReadFile(filepath.Join(s.Path(id), "snapshot.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Meta{}, fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return Meta{}, fmt.Errorf("reading %s: %w", id, err)
	}
	return m, nil
}

// List returns every complete snapshot of the project, oldest first. Temporary (unpublished) snapshots are skipped.
func (s Store) List() ([]Meta, error) {
	ents, err := os.ReadDir(s.dir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		m, err := s.Get(e.Name())
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// Versions returns the snapshots of one name and kind, oldest first.
func (s Store) Versions(kind, name string) ([]Meta, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, m := range all {
		if m.Kind == kind && m.Name == name {
			out = append(out, m)
		}
	}
	return out, nil
}

// Staging returns a fresh temporary directory path for building a snapshot; it is not visible to List until
// Publish renames it (PRD 004 NFR-2). The directory itself is not created.
func (s Store) Staging() (string, error) {
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return "", err
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir(), ".tmp-"+hex.EncodeToString(b))
	// The owner file lets doctor tell a live build's staging from one a crash left behind (PRD 009 FR-6).
	pid := os.Getpid()
	owner := strconv.Itoa(pid)
	if st, err := osproc.StartTimeOf(pid); err == nil {
		owner += " " + strconv.FormatInt(st.UnixNano(), 10)
	}
	if err := os.WriteFile(path+".owner", []byte(owner+"\n"), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// StagingOwner reads which process created a staging path. ok is false when the owner file is missing or
// unreadable (a staging directory from before owner files, or a torn write).
func StagingOwner(staging string) (id osproc.Identity, ok bool) {
	b, err := os.ReadFile(staging + ".owner")
	if err != nil {
		return osproc.Identity{}, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return osproc.Identity{}, false
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil {
		return osproc.Identity{}, false
	}
	id.PID = pid
	if len(f) > 1 {
		if ns, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			id.StartTime = time.Unix(0, ns)
		}
	}
	return id, true
}

// StagingDirs lists the store's staging paths (with or without a directory yet), for doctor.
func (s Store) StagingDirs() ([]string, error) {
	ents, err := os.ReadDir(s.dir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range ents {
		n := strings.TrimSuffix(e.Name(), ".owner")
		if strings.HasPrefix(n, ".tmp-") && !seen[n] {
			seen[n] = true
			out = append(out, filepath.Join(s.dir(), n))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Publish writes meta into staging and renames it to meta.ID. It fails if the id already exists.
func (s Store) Publish(staging string, meta Meta) error {
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "snapshot.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	dst := s.Path(meta.ID)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("snapshot %s already exists", meta.ID)
	}
	if err := os.Rename(staging, dst); err != nil {
		return err
	}
	_ = os.Remove(staging + ".owner")
	return nil
}

// Abandon removes a staging path that will not be published, with its owner file.
func (s Store) Abandon(staging string) {
	_ = os.RemoveAll(staging)
	_ = os.Remove(staging + ".owner")
}

// NextSave returns the next id for an on-demand snapshot named name: name@1, name@2, ...
func (s Store) NextSave(name string) (string, error) {
	vs, err := s.Versions(KindSave, name)
	if err != nil {
		return "", err
	}
	n := 0
	for _, v := range vs {
		if _, after, ok := strings.Cut(v.ID, "@"); ok {
			if k, err := strconv.Atoi(after); err == nil && k > n {
				n = k
			}
		}
	}
	return name + "@" + strconv.Itoa(n+1), nil
}

// Lock takes an exclusive lock for building snapshot name, waiting until ctx is done. Two envs needing the same
// missing golden snapshot build it once (PRD 004 FR-5).
func (s Store) Lock(ctx context.Context, name string) (release func() error, err error) {
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir(), ".lock-"+name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() error {
				defer f.Close()
				return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// GoldenHash computes a golden snapshot's content hash (PRD 004 FR-1, PRD 014 FR-19): the files its inputs match,
// its own definition, the definitions of the volumes it captures, the post_start entries of the snapshot's
// services, every provision hook with its depends_on, and its base's id. The result is the first 6 hex characters
// of a sha256.
func GoldenHash(spec *config.Spec, name, fromID string) (string, error) {
	snap, ok := spec.Snapshots[name]
	if !ok {
		return "", fmt.Errorf("no snapshot %q", name)
	}
	h := sha256.New()
	inputs, err := hooks.InputsHash(spec.Root, snap.Inputs, "")
	if err != nil {
		return "", fmt.Errorf("hashing inputs of %s: %w", name, err)
	}
	fmt.Fprintf(h, "inputs %s\n", inputs)
	fmt.Fprintf(h, "from %s\n", fromID)
	fmt.Fprintf(h, "data %q services %q steps %q\n", Captured(spec, name), snap.Services, snap.Steps)
	for _, e := range Captured(spec, name) {
		v := spec.Volumes[e]
		fmt.Fprintf(h, "entry %s kind %s service %s mount %s\n", e, v.Kind, v.Service, v.Mount)
	}
	for _, name := range buildServices(spec, snap, Captured(spec, name)) {
		svc := spec.Services[name]
		if svc == nil {
			continue
		}
		for _, ps := range svc.PostStart {
			fmt.Fprintf(h, "post_start %s %q %q %q\n", name, ps.Name, ps.Command, ps.Inputs)
		}
	}
	for _, hk := range spec.Hooks[config.HookProvision] {
		fmt.Fprintf(h, "provision %q %q %q %q\n", hk.Name, hk.Run, hk.Inputs, hk.DependsOn)
	}
	return hex.EncodeToString(h.Sum(nil))[:6], nil
}

// buildServices are the services a golden build of snap starts: its services list, else the owners of the captured
// volumes and, transitively, what they depend on (the parser's default for snapshots.*.services).
func buildServices(spec *config.Spec, snap *config.Snapshot, captured []string) []string {
	if len(snap.Services) > 0 {
		out := append([]string(nil), snap.Services...)
		sort.Strings(out)
		return out
	}
	want := map[string]bool{}
	var visit func(n string)
	visit = func(n string) {
		svc, ok := spec.Services[n]
		if !ok || want[n] {
			return
		}
		want[n] = true
		for _, d := range svc.DependsOn {
			visit(d)
		}
	}
	for _, n := range captured {
		if v := spec.Volumes[n]; v != nil && v.Service != "" {
			visit(v.Service)
		}
	}
	out := make([]string, 0, len(want))
	for n := range want {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Captured returns the volumes snapshot name captures: its volumes list, or every volume.
func Captured(spec *config.Spec, name string) []string {
	snap := spec.Snapshots[name]
	if snap != nil && len(snap.Volumes) > 0 {
		out := append([]string(nil), snap.Volumes...)
		sort.Strings(out)
		return out
	}
	return spec.VolumeNames()
}

// Prune deletes versions of a golden snapshot beyond keep, oldest first, never deleting one in inUse (PRD 004
// FR-7). destroy removes a snapshot directory (the backend's Destroy).
func (s Store) Prune(name string, keep int, inUse map[string]bool, destroy func(path string) error) ([]string, error) {
	vs, err := s.Versions(KindGolden, name)
	if err != nil {
		return nil, err
	}
	if keep < 1 {
		keep = 1
	}
	if len(vs) <= keep {
		return nil, nil
	}
	// Only versions older than the newest keep are candidates; in-use ones among them survive too.
	var removed []string
	for _, v := range vs[:len(vs)-keep] {
		if inUse[v.ID] {
			continue
		}
		if err := destroy(s.Path(v.ID)); err != nil {
			return removed, fmt.Errorf("removing %s: %w", v.ID, err)
		}
		removed = append(removed, v.ID)
	}
	return removed, nil
}
