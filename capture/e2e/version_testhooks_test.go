// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks/stamp"
)

// cleanBuild is the version every test here runs as, a child process's included, unless it says otherwise:
// a resume needs one that names its code.
const cleanBuild = "v1.2.0-ae54678"

func init() { stamp.OnVersion(cleanBuild) }

// buildAs makes the tests' build version v until t ends.
func buildAs(t *testing.T, v string) {
	t.Helper()
	stamp.OnVersion(v)
	t.Cleanup(func() { stamp.OnVersion(cleanBuild) })
}

// toolsOf is the tool capture.json and the marker record for the capture at dir.
func toolsOf(t *testing.T, dir string) (inCapture, inMarker string) {
	t.Helper()
	var c, m struct{ Tool string }
	for name, v := range map[string]*struct{ Tool string }{"capture.json": &c, marker.Name: &m} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return c.Tool, m.Tool
}

func TestBuildVersion(t *testing.T) {
	t.Run("T-CAP-254", func(t *testing.T) {
		t.Run("capture.json and the marker name the build", func(t *testing.T) {
			for _, build := range []string{cleanBuild, "v1.3.0-1234567"} {
				buildAs(t, build)
				b := serve(t, nil)
				r, _ := newRun(t, b)
				clean(t, complete(t, r))
				want := "tyto capture " + build
				if inCapture, inMarker := toolsOf(t, r.Out.Path); inCapture != want || inMarker != want {
					t.Errorf("built as %s: capture.json tool %q, marker tool %q; want both %q", build, inCapture, inMarker,
						want)
				}
			}
		})
		killedAs := func(t *testing.T, b *bmc, build string) string {
			t.Helper()
			buildAs(t, build)
			r := killable(t, b)
			killRun(t, r, "journal", 5)
			return r.Out.Path
		}
		t.Run("a resume by another build is refused", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			dir := killedAs(t, b, cleanBuild)
			buildAs(t, "v1.3.0-1234567")
			refusedResume(t, b, copyCapture(t, dir), nil)
			buildAs(t, cleanBuild+"-dirty")
			refusedResume(t, b, copyCapture(t, dir), nil)
			buildAs(t, cleanBuild)
			resumedSends(t, b, dir, nil)
		}))
		t.Run("a resume by a build that names no code is refused, its own capture too", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			for _, build := range []string{"ae54678-dirty", "v1.2.1-0.20261125100000-ae546781f0c2+dirty", "unknown"} {
				dir := killedAs(t, b, build)
				if inCapture, _ := toolsOf(t, dir); inCapture != "tyto capture "+build {
					t.Fatalf("capture.json tool %q, want it made by %s", inCapture, build)
				}
				buildAs(t, build)
				refusedResume(t, b, dir, nil)
			}
			// The admitting side: a bare hash names its code.
			resumedSends(t, b, killedAs(t, b, "ae54678"), nil)
		}))
	})
}
