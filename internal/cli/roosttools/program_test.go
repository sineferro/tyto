// SPDX-License-Identifier: BSD-3-Clause

package roosttools_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/testing/testkit"
)

// The commands of another program name it, and read its variables, wherever tyto's name itself.
func TestAnotherProgram(t *testing.T) {
	nest := config.Program{Name: "nest", Env: "NEST_"}
	run := func(environ []string, args ...string) (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		root := cli.New(nest, "usage: nest", roosttools.Tools(), environ)
		code = cli.Run(context.Background(), root, args, nil, &out, &errs)
		return code, out.String(), errs.String()
	}
	var each func(under []string, tools []cli.Tool)
	each = func(under []string, tools []cli.Tool) {
		for _, tool := range tools {
			path := slices.Concat(under, strings.Fields(tool.Use)[:1])
			code, help, _ := run(nil, slices.Concat(path, []string{"--help"})...)
			if code != 0 || !strings.Contains(help, "\n  nest "+strings.Join(path, " ")) {
				t.Errorf("%q: exit %d, help %q; want 0 and the program named", path, code, help)
			}
			for _, wrong := range []string{"tyto", "TYTO", "{program}", "{env}"} {
				if strings.Contains(help, wrong) {
					t.Errorf("%q: the help holds %q:\n%s", path, wrong, help)
				}
			}
			each(path, tool.Sub)
		}
	}
	each(nil, roosttools.Tools())
	dir := t.TempDir()
	absent, conf := filepath.Join(dir, "absent"), filepath.Join(dir, "conf")
	testkit.Must(t, os.WriteFile(conf, []byte("keep-logs: maybe\n"), 0o600))
	for _, c := range []struct {
		name    string
		environ []string
		args    []string
		want    string
	}{
		{"a variable of its own that no command reads", []string{"NEST_KEYS=x"}, []string{"record"},
			"nest record: NEST_KEYS is set, and nest record reads no such variable: unset it\n"},
		{"one whose name is not plain", []string{"NEST_a=x"}, []string{"record"},
			"nest record: a NEST_ variable is set whose name nest never uses: unset it\n"},
		{"tyto's, and the test lanes'", []string{"TYTO_KEYS=x", "NEST_TEST_A=x"}, []string{"record"},
			"nest record: --intent is required: read-only or write\n"},
		{"the roost it names", []string{"NEST_ROOST=" + absent}, []string{"capture"},
			"nest capture: --roost names no directory\n"},
		{"no credentials", nil,
			[]string{"capture", "--target", "https://127.0.0.1:1", "--label", "p", "--raw", "--out", absent},
			"nest capture: NEST_USER and NEST_PASSWORD are not both set, and standard input and error are not both terminals\n"},
		{"a family there is none of", nil,
			[]string{"capture", "--target", "https://127.0.0.1:1", "--label", "p", "--family", "x"},
			"nest capture: --family names no family this build or the roost has\n"},
		{"a command it points to", nil, []string{"capture", "sanitize"},
			"nest capture sanitize: --in is required: a trace or metrics file alone is sanitized by nest record sanitize\n"},
		{"a setting it cannot take", nil, []string{"record", "sanitize", "--config", conf},
			"nest record sanitize: a setting or the settings file is not as required: see nest record sanitize --help\n"},
	} {
		if code, stdout, stderr := run(c.environ, c.args...); code != 2 || stdout != "" || stderr != c.want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2 and %q", c.name, code, stdout, stderr, c.want)
		}
	}
}
