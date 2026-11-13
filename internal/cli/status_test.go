package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/engine"
)

// TestStatusVolumes is PRD 014 FR-18: status and status --json say "volumes", not "data".
func TestStatusVolumes(t *testing.T) {
	st := &engine.StatusView{ID: "01X", Slug: "abcd", State: "running", Ports: map[string]int{"web": 41000},
		Volumes: []engine.VolumeView{{Name: "pgdata", Path: "/state/envs/01X/pgdata", Backend: "apfs", Size: 2048, Base: "seeded@abc123"}}}
	var out bytes.Buffer
	printStatus(&out, st)
	if !strings.Contains(out.String(), "  volume  pgdata") || strings.Contains(out.String(), "  data") {
		t.Errorf("status output:\n%s", out.String())
	}
	out.Reset()
	printSummary(&out, &config.Spec{}, st, "")
	if !strings.Contains(out.String(), "  volume pgdata") {
		t.Errorf("summary output:\n%s", out.String())
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"volumes":[{"name":"pgdata"`) || strings.Contains(string(b), `"data":`) {
		t.Errorf("status JSON: %s", b)
	}
}
