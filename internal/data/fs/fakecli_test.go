package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeZFS is a stateful stand-in for the zfs CLI. State lives in files under $FAKEZFS_STATE: datasets
// ("name\tmountpoint"), snaps (one per line), clones ("snap\tclone"), origins ("dataset\tsnap") and log (argv per
// call). A file named deny makes `create` fail with "permission denied".
const fakeZFS = `#!/bin/sh
S="$FAKEZFS_STATE"
echo "$*" >> "$S/log"
touch "$S/datasets" "$S/snaps" "$S/clones" "$S/origins"
case "$1" in
list)
  if [ "$3" = "-t" ] && [ "$4" = "snapshot" ]; then
    eval last=\${$#}
    grep "^$last@" "$S/snaps" || true
  else
    cat "$S/datasets"
  fi ;;
get)
  prop="$5"; name="$6"
  if [ "$prop" = "clones" ]; then
    v=$(awk -F'\t' -v s="$name" '$1==s{print $2}' "$S/clones" | paste -sd, -)
  else
    v=$(awk -F'\t' -v d="$name" '$1==d{print $2}' "$S/origins")
  fi
  [ -n "$v" ] && echo "$v" || echo "-" ;;
create)
  if [ -f "$S/deny" ]; then echo "cannot create '$4': permission denied" >&2; exit 1; fi
  mp="${3#mountpoint=}"; printf '%s\t%s\n' "$4" "$mp" >> "$S/datasets"; mkdir -p "$mp" ;;
snapshot)
  echo "$2" >> "$S/snaps" ;;
clone)
  mp="${3#mountpoint=}"; printf '%s\t%s\n' "$5" "$mp" >> "$S/datasets"
  printf '%s\t%s\n' "$4" "$5" >> "$S/clones"; printf '%s\t%s\n' "$5" "$4" >> "$S/origins"; mkdir -p "$mp" ;;
promote)
  awk -F'\t' -v c="$2" '$2!=c' "$S/clones" > "$S/c.tmp" && mv "$S/c.tmp" "$S/clones" ;;
destroy)
  if [ "$2" = "-r" ]; then
    mp=$(awk -F'\t' -v d="$3" '$1==d{print $2}' "$S/datasets")
    awk -F'\t' -v d="$3" '$1!=d' "$S/datasets" > "$S/d.tmp" && mv "$S/d.tmp" "$S/datasets"
    grep -v "^$3@" "$S/snaps" > "$S/s.tmp"; mv "$S/s.tmp" "$S/snaps"
    [ -n "$mp" ] && rm -rf "$mp"
  else
    grep -vx "$2" "$S/snaps" > "$S/s.tmp"; mv "$S/s.tmp" "$S/snaps"
  fi ;;
*) echo "fake zfs: unsupported $*" >&2; exit 2 ;;
esac
`

func newFakeZFS(t *testing.T) (*ZFS, string, string) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "zfs")
	if err := os.WriteFile(cli, []byte(fakeZFS), 0o755); err != nil {
		t.Fatal(err)
	}
	mnt, err := filepath.EvalSymlinks(filepath.Join(dir))
	if err != nil {
		t.Fatal(err)
	}
	mnt = filepath.Join(mnt, "pool")
	if err := os.Mkdir(mnt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "datasets"), []byte("tank\t/nonexistent-tank\ntank/data\t"+mnt+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEZFS_STATE", state)
	return &ZFS{CLI: cli}, mnt, state
}

// mutations returns the logged zfs calls that change state, in order.
func mutations(t *testing.T, state string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "log"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		switch strings.Fields(line)[0] {
		case "create", "snapshot", "clone", "promote", "destroy":
			out = append(out, line)
		}
	}
	return out
}

func TestZFSCommandSequence(t *testing.T) {
	z, mnt, state := newFakeZFS(t)
	ctx := context.Background()
	a := filepath.Join(mnt, "envs", "A")
	b := filepath.Join(mnt, "envs", "B")

	if err := z.CreateRoot(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := z.CreateRoot(ctx, a); err != nil {
		t.Fatalf("second CreateRoot: %v", err)
	}
	if err := z.Clone(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if err := z.Destroy(ctx, a); err != nil {
		t.Fatal(err)
	}
	if !exists(b) {
		t.Fatal("destroying the source removed its clone")
	}
	if err := z.Destroy(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := z.Destroy(ctx, b); err != nil {
		t.Fatalf("second Destroy: %v", err)
	}

	snap := `tank/data/spwn-envs_A@spwn-[0-9a-f]{8}`
	want := []string{
		`^create -o mountpoint=` + regexp.QuoteMeta(a) + ` tank/data/spwn-envs_A$`,
		`^snapshot ` + snap + `$`,
		`^clone -o mountpoint=` + regexp.QuoteMeta(b) + ` ` + snap + ` tank/data/spwn-envs_B$`,
		`^promote tank/data/spwn-envs_B$`,
		`^destroy -r tank/data/spwn-envs_A$`,
		`^destroy -r tank/data/spwn-envs_B$`,
		`^destroy ` + snap + `$`,
	}
	got := mutations(t, state)
	if len(got) != len(want) {
		t.Fatalf("zfs mutations:\n%s\nwant %d calls", strings.Join(got, "\n"), len(want))
	}
	for i, w := range want {
		if !regexp.MustCompile(w).MatchString(got[i]) {
			t.Errorf("call %d = %q, want match %q", i, got[i], w)
		}
	}
}

func TestZFSPermissionHint(t *testing.T) {
	z, mnt, state := newFakeZFS(t)
	if err := os.WriteFile(filepath.Join(state, "deny"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := z.CreateRoot(context.Background(), filepath.Join(mnt, "envs", "A"))
	var pe *PermissionError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *PermissionError", err)
	}
	if !strings.Contains(pe.Hint, "zfs allow -u ") || !strings.HasSuffix(pe.Hint, " tank") {
		t.Errorf("hint = %q", pe.Hint)
	}
	if !strings.Contains(err.Error(), "zfs allow") {
		t.Errorf("error does not carry the hint: %v", err)
	}
}

func TestZFSRefusesOtherPool(t *testing.T) {
	z, mnt, state := newFakeZFS(t)
	other := filepath.Join(filepath.Dir(mnt), "other")
	_ = os.Mkdir(other, 0o755)
	f, _ := os.OpenFile(filepath.Join(state, "datasets"), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("scratch\t" + other + "\n")
	f.Close()
	ctx := context.Background()
	a := filepath.Join(mnt, "A")
	if err := z.CreateRoot(ctx, a); err != nil {
		t.Fatal(err)
	}
	err := z.Clone(ctx, a, filepath.Join(other, "B"))
	if !errors.Is(err, ErrCrossFilesystem) {
		t.Fatalf("err = %v, want ErrCrossFilesystem", err)
	}
}

func TestZFSNonRootClonesFileByFile(t *testing.T) {
	z, mnt, state := newFakeZFS(t)
	src := filepath.Join(mnt, "plain")
	_ = os.MkdirAll(filepath.Join(src, "x"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "x", "f"), []byte("data"), 0o644)
	dst := filepath.Join(mnt, "copy")
	if err := z.Clone(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	if got := readString(t, filepath.Join(dst, "x", "f")); got != "data" {
		t.Errorf("copied %q", got)
	}
	for _, m := range mutationsOrEmpty(state) {
		t.Errorf("unexpected zfs mutation %q for a non-root clone", m)
	}
}

func mutationsOrEmpty(state string) []string {
	b, _ := os.ReadFile(filepath.Join(state, "log"))
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] != "list" && f[0] != "get" {
			out = append(out, line)
		}
	}
	return out
}

const fakeBtrfsDeny = `#!/bin/sh
echo "$*" >> "$FAKEBTRFS_LOG"
case "$1 $2" in
"subvolume show") exit 1 ;;
"subvolume create") echo "ERROR: cannot create subvolume '$3': Operation not permitted" >&2; exit 1 ;;
esac
exit 2
`

func TestBtrfsPermissionHint(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "btrfs")
	if err := os.WriteFile(cli, []byte(fakeBtrfsDeny), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEBTRFS_LOG", filepath.Join(dir, "log"))
	err := (&Btrfs{CLI: cli}).CreateRoot(context.Background(), filepath.Join(dir, "root"))
	var pe *PermissionError
	if !errors.As(err, &pe) || !strings.Contains(pe.Hint, "user_subvol_rm_allowed") {
		t.Fatalf("err = %v, want *PermissionError with the mount hint", err)
	}
}

func TestBtrfsRefusesNonEmptyNonSubvolume(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "btrfs")
	_ = os.WriteFile(cli, []byte(fakeBtrfsDeny), 0o755)
	t.Setenv("FAKEBTRFS_LOG", filepath.Join(dir, "log"))
	root := filepath.Join(dir, "root")
	_ = os.MkdirAll(root, 0o755)
	_ = os.WriteFile(filepath.Join(root, "keep"), []byte("x"), 0o644)
	if err := (&Btrfs{CLI: cli}).CreateRoot(context.Background(), root); err == nil {
		t.Fatal("CreateRoot over a non-empty plain directory succeeded")
	}
	if !exists(filepath.Join(root, "keep")) {
		t.Error("CreateRoot removed existing data")
	}
}
