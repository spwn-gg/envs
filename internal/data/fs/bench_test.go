package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// BenchmarkCloneTree clones a 200 MB tree of 1,000 files with every backend available here (PRD 003 NFR-1).
func BenchmarkCloneTree(b *testing.B) {
	dir := b.TempDir()
	src := filepath.Join(dir, "src")
	payload := make([]byte, 200*1024)
	for i := range payload {
		payload[i] = byte(i)
	}
	for i := range 1000 {
		d := filepath.Join(src, fmt.Sprintf("d%02d", i/100))
		if err := os.MkdirAll(d, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("f%03d", i)), payload, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	backends := []Backend{NewCopy()}
	if runtime.GOOS == "darwin" && probeClonefile(dir) {
		backends = append(backends, NewAPFS())
	}
	if runtime.GOOS == "linux" && probeFICLONE(dir) {
		backends = append(backends, NewReflink())
	}
	ctx := context.Background()
	for _, be := range backends {
		b.Run(string(be.Kind()), func(b *testing.B) {
			b.SetBytes(200 * 1024 * 1000)
			n := 0
			for b.Loop() {
				dst := filepath.Join(dir, fmt.Sprintf("%s-%d", be.Kind(), n))
				n++
				if err := be.Clone(ctx, src, dst); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := be.Destroy(ctx, dst); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
