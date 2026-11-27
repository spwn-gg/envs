package agentctx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The env file (PRD 016): the env's identity, ports and [env_file].environment as KEY=value, so the shell, test
// runners, frameworks that load .env files and the agent see what spwn gives host processes.

// EnvVar is one entry of the env file. Order is kept in the dotenv form.
type EnvVar struct {
	Key, Value string
}

// envFileMarker opens a dotenv env file; the JSON form carries the key "_spwn" instead. Either tells spwn the file
// is its own to overwrite or remove (FR-6, FR-7).
const envFileMarker = "# spwn env "

// RenderEnvFile renders vars for envID as a dotenv file (format "dotenv" or "") or a JSON object ("json"), each
// opening with the marker (FR-5). The same input gives byte-identical output.
func RenderEnvFile(envID, format string, vars []EnvVar) ([]byte, error) {
	switch format {
	case "", "dotenv":
		var b bytes.Buffer
		fmt.Fprintf(&b, "%s%s: written by spwn up; do not edit\n", envFileMarker, envID)
		for _, v := range vars {
			fmt.Fprintf(&b, "%s=%s\n", v.Key, dotenvValue(v.Value))
		}
		return b.Bytes(), nil
	case "json":
		m := make(map[string]string, len(vars)+1)
		m["_spwn"] = envID
		for _, v := range vars {
			m[v.Key] = v.Value
		}
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	}
	return nil, fmt.Errorf("env file format %q: want dotenv or json", format)
}

// dotenvValue quotes v when a shell or a dotenv reader would otherwise split, comment or expand it: whitespace, #,
// quotes, backslashes, $ and backticks. Inside the double quotes `"`, `\`, `$` and the backtick are escaped with a
// backslash and a newline stays a newline, which `. ./env` in sh and dotenv libraries read the same way.
func dotenvValue(v string) string {
	if !strings.ContainsAny(v, " \t\r\n#\"'\\$`") {
		return v
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		switch r {
		case '"', '\\', '$', '`':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// IsEnvFile reports whether b is an env file spwn wrote, in either format.
func IsEnvFile(b []byte) bool {
	if bytes.HasPrefix(b, []byte(envFileMarker)) {
		return true
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	_, ok := m["_spwn"].(string)
	return ok
}

// WriteEnvFile writes content to path with mode, atomically (a temp file in the same directory, then a rename). A
// file at path that spwn did not write is never replaced, so a user's own .env.local makes the write fail instead
// of disappearing (FR-6). Unchanged content is left alone apart from its mode (FR-8).
func WriteEnvFile(path string, content []byte, mode os.FileMode) error {
	cur, err := os.ReadFile(path)
	switch {
	case err == nil && !IsEnvFile(cur):
		return fmt.Errorf("%s exists and was not written by spwn: choose another [env_file] path or remove the file", path)
	case err == nil && bytes.Equal(cur, content):
		return os.Chmod(path, mode)
	case err != nil && !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// RemoveEnvFile removes the env file at path when spwn wrote it (FR-7). A missing file, or one without the marker,
// is left alone.
func RemoveEnvFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !IsEnvFile(b) {
		return nil
	}
	return os.Remove(path)
}
