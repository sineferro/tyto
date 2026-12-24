// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/serve"
)

var tables = map[string][]config.Flag{"capture": capture.Flags, "record": record.Flags, "record verify": record.VerifyFlags,
	"record ipmi": record.ShimFlags, "capture sanitize": sanitize.Flags, "record sanitize": sanitize.PairedFlags,
	"capture verify": sanitize.VerifyFlags, "serve": serve.Flags}

// Every flag of every command reads as its library reads it: a boolean as strconv.ParseBool takes it, a duration as
// time.ParseDuration does, and text as given; what neither takes is refused before the library sees it.
func TestTablesAgree(t *testing.T) {
	for name, flags := range tables {
		for _, f := range flags {
			if f.Secret {
				if _, _, err := cli.Parse(flags, []string{"--" + f.Name, "x"}); err == nil {
					t.Errorf("%s --%s: a secret taken on the command line", name, f.Name)
				}
				continue
			}
			if f.Where == config.Config || f.Where == config.Default {
				if _, _, err := cli.Parse(flags, []string{"--" + f.Name + "=1"}); err == nil {
					t.Errorf("%s --%s: a setting of the file taken on the command line", name, f.Name)
				}
				continue
			}
			var rows []struct{ argv, want string }
			switch {
			case f.Kind == config.Bool:
				rows = []struct{ argv, want string }{{"", "true"}, {"=1", "true"}, {"=F", "false"}, {"=maybe", ""}}
			case f.Kind == config.Duration:
				rows = []struct{ argv, want string }{{"=90m", "1h30m0s"}, {"=5", ""}, {"=x", ""}}
			case f.Bare != "":
				rows = []struct{ argv, want string }{{"", f.Bare}, {"=maybe", "maybe"}}
			default:
				rows = []struct{ argv, want string }{{"=x y", "x y"}, {"=", ""}}
			}
			for _, r := range rows {
				set, _, err := cli.Parse(flags, []string{"--" + f.Name + r.argv})
				refused := f.Kind != config.Text && r.want == ""
				switch {
				case refused && err == nil:
					t.Errorf("%s --%s%s: read as %q, want it refused", name, f.Name, r.argv, set[f.Name])
				case !refused && (err != nil || set[f.Name] != r.want):
					t.Errorf("%s --%s%s: %q, %v; want %q", name, f.Name, r.argv, set[f.Name], err, r.want)
				}
				if v, ok := set[f.Name]; ok && f.Kind == config.Bool {
					if _, err := strconv.ParseBool(v); err != nil {
						t.Errorf("%s --%s%s: %q, which the library cannot read", name, f.Name, r.argv, v)
					}
				}
				if v, ok := set[f.Name]; ok && f.Kind == config.Duration {
					if _, err := time.ParseDuration(v); err != nil {
						t.Errorf("%s --%s%s: %q, which the library cannot read", name, f.Name, r.argv, v)
					}
				}
			}
		}
	}
}
