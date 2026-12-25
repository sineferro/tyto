// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/commands"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/version"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	tyto "github.com/sineferro/tyto/internal/command"
)

// Each program goes on with a capture that the other began with the same roost, and not with another's. The test stamps the
// build, which every test of the package shares, so it is not run beside them.
func TestCaptureResumedByTheOther(t *testing.T) {
	programs := map[string]func(args, environ []string, stderr io.Writer) int{
		"tyto": func(args, environ []string, stderr io.Writer) int {
			return tyto.Run(t.Context(), args, environ, strings.NewReader(""), io.Discard, stderr)
		},
		"roost": func(args, environ []string, stderr io.Writer) int {
			program := config.Program{Name: "roost", Env: "ROOST_", Other: "TYTO_", Roost: "roost"}
			root := cli.New(program, "", commands.Tools(), environ)
			return cli.Run(context.WithoutCancel(t.Context()), root, args, strings.NewReader(""), io.Discard, stderr)
		},
	}
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		settings := filepath.Join(t.TempDir(), "settings.yaml")
		testkit.Must(t, os.WriteFile(settings, []byte("interval: 0s\npass2-delay: 0s\n"), 0o600))
		defer version.OnStamp("")
		capture := func(r *replay, program, roost string, args ...string) (int, string) {
			version.OnStamp(roost)
			prefix := strings.ToUpper(program) + "_"
			environ := []string{prefix + "USER=" + replayAccount.UserName, prefix + "PASSWORD=" + replayAccount.Password}
			target := "https://" + r.n.RedfishAddr().String()
			args = append([]string{"capture", "--target", target, "--insecure", "--raw"}, args...)
			var stderr bytes.Buffer
			code := programs[program](args, environ, &stderr)
			return code, stderr.String()
		}
		for first, second := range map[string]string{"tyto": "roost", "roost": "tyto"} {
			r := modelServed(t, modelledCfg(t, m, m.Bundles(t)[0]))
			out := filepath.Join(t.TempDir(), "out")
			if code, stderr := capture(r, first, "v0.1.0", "--label", "node", "--config", settings, "--max-requests", "20",
				"--out", out); code != 10 {
				t.Fatalf("%s: the capture exited %d, want 10 at its cap (stderr %q)", first, code, stderr)
			}
			if code, stderr := capture(r, second, "v0.2.0", "--resume", out, "--max-requests", "5000"); code != 2 ||
				!strings.Contains(stderr, "another build") {
				t.Errorf("%s with another roost: the resume of %s's exited %d (stderr %q), want it refused", second, first,
					code, stderr)
			}
			if code, stderr := capture(r, second, "v0.1.0", "--resume", out, "--max-requests", "5000"); code != 0 {
				t.Errorf("%s: the resume of %s's exited %d, want 0 (stderr %q)", second, first, code, stderr)
			}
		}
	})
}
