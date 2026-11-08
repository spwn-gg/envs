package fs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

// runCLI runs a filesystem tool and returns its stdout. Failures carry the tool's stderr; refusals for lack of
// privileges become *PermissionError with hint.
func runCLI(ctx context.Context, cli, op, hint string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, cli, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		base := fmt.Errorf("%s %s: %s", filepath.Base(cli), strings.Join(args, " "), msg)
		if isPermission(msg) {
			return "", &PermissionError{Op: op, Err: base, Hint: hint}
		}
		if isXDev(msg) {
			return "", fmt.Errorf("%w: %w", ErrCrossFilesystem, base)
		}
		return "", base
	}
	return stdout.String(), nil
}

func isPermission(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{"permission denied", "insufficient privileges", "operation not permitted"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

func isXDev(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "invalid cross-device link")
}

func currentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "$USER"
}

func randSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// absClean returns path made absolute and cleaned, with symlinks resolved in its longest existing prefix (so
// /var and /private/var on macOS compare equal).
func absClean(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p = filepath.Clean(p)
	existing, rest := p, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return p, nil
	}
	return filepath.Join(resolved, rest), nil
}

// isEmptyDir reports whether path is an existing empty directory.
func isEmptyDir(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}
