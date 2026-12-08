package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"

	"github.com/spwn-gg/envs/internal/api"
)

// Version is the release the binary was built from. Release builds stamp it with
// -ldflags "-X github.com/spwn-gg/envs/internal/cli.Version=v1.2.3" (see .goreleaser.yaml);
// a plain `go build` or `go install` reports the module version Go recorded, or "dev".
var Version = ""

// versionInfo is what `spwn version` prints and the --json result it encodes.
type versionInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// currentVersion fills versionInfo from the stamped Version, else from the
// build info `go install module@version` records.
func currentVersion() versionInfo {
	v := versionInfo{Version: Version, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		if v.Version == "" {
			v.Version = "dev"
		}
		return v
	}
	if v.Version == "" {
		v.Version = info.Main.Version
		if v.Version == "" || v.Version == "(devel)" {
			v.Version = "dev"
		}
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 12 {
			v.Commit = s.Value[:12]
		}
	}
	return v
}

// runVersion is `spwn version`: the version on stdout, with --json as a result object.
func runVersion(asJSON bool, stdout, stderr io.Writer) int {
	v := currentVersion()
	if asJSON {
		raw, err := json.Marshal(v)
		if err != nil {
			fmt.Fprintf(stderr, "spwn: encoding version: %v\n", err)
			return ExitError
		}
		if err := json.NewEncoder(stdout).Encode(api.Response{Result: raw}); err != nil {
			fmt.Fprintf(stderr, "spwn: writing output: %v\n", err)
			return ExitError
		}
		return ExitOK
	}
	if v.Commit != "" {
		fmt.Fprintf(stdout, "spwn %s (%s) %s %s/%s\n", v.Version, v.Commit, v.Go, v.OS, v.Arch)
	} else {
		fmt.Fprintf(stdout, "spwn %s %s %s/%s\n", v.Version, v.Go, v.OS, v.Arch)
	}
	return ExitOK
}
