package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// BinaryVersion identifies the running binary by a hash of its contents, so a client and a daemon built from
// different sources disagree even when both report the same module version (PRD 007 FR-6).
func BinaryVersion() string {
	exe, err := os.Executable()
	if err != nil {
		return "unknown"
	}
	f, err := os.Open(exe)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}
