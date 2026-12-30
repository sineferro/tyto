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
// build, which every test of the package shares, so it is not run beside them, and its captures of one stamp run at once.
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
	capture := func(r *replay, program string, args ...string) (int, string) {
		prefix := strings.ToUpper(program) + "_"
		environ := []string{prefix + "USER=" + replayAccount.UserName, prefix + "PASSWORD=" + replayAccount.Password}
		target := "https://" + r.n.RedfishAddr().String()
		args = append([]string{"capture", "--target", target, "--insecure", "--raw"}, args...)
		var stderr bytes.Buffer
		code := programs[program](args, environ, &stderr)
		return code, stderr.String()
	}
	settings := filepath.Join(t.TempDir(), "settings.yaml")
	testkit.Must(t, os.WriteFile(settings, []byte("interval: 0s\npass2-delay: 0s\n"), 0o600))
	type begun struct {
		machine, first, second, out string
		r                           *replay
	}
	var all []begun
	served := t // the nodes outlive the machines' subtests
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		for first, second := range map[string]string{"tyto": "roost", "roost": "tyto"} {
			all = append(all, begun{m.Name, first, second, filepath.Join(served.TempDir(), "out"),
				modelServed(served, modelledCfg(served, m, m.Bundles(t)[0]))})
		}
	})
	defer version.OnStamp("")
	for _, step := range []struct {
		name, roost string
		run         func(t *testing.T, b begun)
	}{
		{"one begins, to its cap", "v0.1.0", func(t *testing.T, b begun) {
			if code, stderr := capture(b.r, b.first, "--label", "node", "--config", settings, "--max-requests", "20",
				"--out", b.out); code != 10 {
				t.Errorf("the capture exited %d, want 10 at its cap (stderr %q)", code, stderr)
			}
		}},
		{"the other refuses with another roost", "v0.2.0", func(t *testing.T, b begun) {
			if code, stderr := capture(b.r, b.second, "--resume", b.out, "--max-requests", "5000"); code != 2 ||
				!strings.Contains(stderr, "another build") {
				t.Errorf("the resume exited %d (stderr %q), want it refused", code, stderr)
			}
		}},
		{"the other goes on with the same roost", "v0.1.0", func(t *testing.T, b begun) {
			if code, stderr := capture(b.r, b.second, "--resume", b.out, "--max-requests", "5000"); code != 0 {
				t.Errorf("the resume exited %d, want 0 (stderr %q)", code, stderr)
			}
		}},
	} {
		version.OnStamp(step.roost)
		t.Run(step.name, func(t *testing.T) {
			for _, b := range all {
				t.Run(b.machine+" from "+b.first+" to "+b.second, func(t *testing.T) {
					t.Parallel()
					step.run(t, b)
				})
			}
		})
	}
}
