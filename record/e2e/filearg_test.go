// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/record"
)

// fileArgs moves the settings of args that are no flags into a settings file, merged with the one --config names, as
// a test names them in the shape they once had. A key the line gives is the line's, not the file's.
func fileArgs(t *testing.T, args []string) []string {
	t.Helper()
	moved := map[string]bool{}
	for _, f := range record.Flags {
		if f.Where == config.Config || f.Where == config.Default && fixedFromFile {
			moved[f.Name] = true
		}
	}
	keys := map[string]string{}
	var rest []string
	var file string
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		switch {
		case !strings.HasPrefix(args[i], "--"):
			rest = append(rest, args[i])
		case name == "config" && joined:
			file = value
		case name == "config" && i+1 < len(args):
			i++
			file = args[i]
		case moved[name] && joined:
			keys[name] = value
		case moved[name] && i+1 < len(args):
			i++
			keys[name] = args[i]
		default:
			rest = append(rest, args[i])
		}
	}
	if len(keys) == 0 {
		if file != "" {
			rest = append(rest, "--config", file)
		}
		return rest
	}
	var body strings.Builder
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			if name, _, _ := strings.Cut(line, ":"); keys[name] == "" {
				body.WriteString(line)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		body.WriteString(name + ": " + keys[name] + "\n")
	}
	path := t.TempDir() + "/record.yaml"
	if err := os.WriteFile(path, []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return append(rest, "--config", path)
}
