// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/capture"
)

// TestFullDisk pins that a run whose output takes no more files, wherever that starts after the login, logs out, ends as
// write-error, and goes on in a resume once there is room.
func TestFullDisk(t *testing.T) {
	const a, b2 = "/redfish/v1/A", "/redfish/v1/B"
	for name, from := range map[string]struct{ method, target string }{
		"from the first resource on":  {"GET", a},
		"from a later resource on":    {"GET", b2},
		"from the logout on, the end": {"DELETE", session1},
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			b := serveTree(t, at("/redfish/v1/", rootLinking(a, b2)), at(a, "{}"), at(b2, "{}"))
			r := killable(t, b)
			dirs := []string{filepath.Join(r.Out.Path, "bodies"), r.Out.Path}
			writable := func(mode os.FileMode) {
				for _, d := range dirs {
					if err := os.Chmod(d, mode); err != nil {
						t.Error(err)
					}
				}
			}
			capture.OnSend(func(method, target string) (string, string) {
				if method == from.method && target == from.target {
					writable(0o500)
				}
				return method, target
			})
			t.Cleanup(func() { capture.OnSend(nil) })
			res := complete(t, r)
			capture.OnSend(nil)
			writable(0o700)
			if res.err != nil || res.sum.Exit != 10 || res.sum.Stop != "write-error" || res.sum.Ended {
				t.Errorf("run = %v, ended %v; want exit 10, write-error, to be resumed", res, res.sum.Ended)
			}
			noneLive(t, b)
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			wasRead(t, b, a, b2)
		}))
	}
}
