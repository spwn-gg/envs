package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// InputsHash returns the hex sha256 of a hook's run string and the paths and
// contents of every regular file under root matching globs. Globs are
// slash-separated and relative to root; "**" matches any number of directories
// and the other segments use path.Match syntax. A glob without wildcards that
// names a directory covers every file beneath it. A glob that matches nothing
// contributes nothing. Paths are hashed sorted, so the result depends only on
// what the files hold, never on mtimes or walk order.
func InputsHash(root string, globs []string, run string) (string, error) {
	files := map[string]bool{}
	for _, g := range globs {
		if err := collect(root, g, files); err != nil {
			return "", err
		}
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	h := sha256.New()
	fmt.Fprintf(h, "run %d\x00%s\x00", len(run), run)
	for _, p := range paths {
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			return "", err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return "", err
		}
		io.WriteString(h, "file "+strconv.Itoa(len(p))+"\x00"+p+"\x00"+strconv.FormatInt(fi.Size(), 10)+"\x00")
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func collect(root, glob string, files map[string]bool) error {
	g := path.Clean(strings.TrimPrefix(filepath.ToSlash(glob), "./"))
	if g == "." || path.IsAbs(g) || g == ".." || strings.HasPrefix(g, "../") {
		return fmt.Errorf("input %q must be a relative path inside the worktree", glob)
	}
	segs := strings.Split(g, "/")
	lit := 0
	for lit < len(segs) && !hasMeta(segs[lit]) {
		lit++
	}
	base := filepath.Join(root, filepath.FromSlash(path.Join(segs[:lit]...)))

	if lit == len(segs) {
		// No wildcards: a file, or every file under a directory.
		fi, err := os.Stat(base)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			files[g] = true
			return nil
		}
		if !fi.IsDir() {
			return nil
		}
		return walk(root, base, func(rel string) { files[rel] = true })
	}

	if _, err := os.Stat(base); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return walk(root, base, func(rel string) {
		if match(segs, strings.Split(rel, "/")) {
			files[rel] = true
		}
	})
}

// walk calls fn with the root-relative slash path of every regular file (or
// symlink to one) under dir.
func walk(root, dir string, fn func(rel string)) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			fi, err := os.Stat(p)
			if err != nil || !fi.Mode().IsRegular() {
				return nil // dangling or non-file links are not inputs
			}
		} else if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel))
		return nil
	})
}

func hasMeta(s string) bool {
	return strings.ContainsAny(s, `*?[\`)
}

// match reports whether path segments name match pattern segments pat, where a
// "**" segment matches zero or more segments.
func match(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			for i := 0; i <= len(name); i++ {
				if match(rest, name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}
