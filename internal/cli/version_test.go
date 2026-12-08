package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
)

func TestVersion(t *testing.T) {
	code, stdout, stderr := run(t, "version")
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if !strings.HasPrefix(stdout, "spwn ") || !strings.Contains(stdout, "/") {
		t.Errorf("stdout = %q, want \"spwn <version> <go> <os>/<arch>\"", stdout)
	}

	code, stdout, _ = run(t, "version", "--json")
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	var resp api.Response
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		t.Fatalf("stdout %q is not a response: %v", stdout, err)
	}
	var v versionInfo
	if err := json.Unmarshal(resp.Result, &v); err != nil {
		t.Fatalf("result %s: %v", resp.Result, err)
	}
	if v.Version == "" || v.Go == "" || v.OS == "" || v.Arch == "" {
		t.Errorf("result = %+v, want every field set", v)
	}
}
