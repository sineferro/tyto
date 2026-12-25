// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/local"
)

func TestServeProvenance(t *testing.T) {
	t.Run("T-ROOST-069", func(t *testing.T) {
		dir := local.TestRoostDir()
		r, err := roostdir.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := r.Digest()
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		named := func(t *testing.T, family string, args ...string) (gotDigest, gotRevision *string) {
			t.Helper()
			_, admin, _ := launched(t, "", append([]string{"--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"),
				"--family", family, "--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0"}, args...)...)
			var status struct {
				Digest   *string `json:"roostDigest"`
				Revision *string `json:"roostRevision"`
			}
			if err := json.Unmarshal([]byte(nodetest.AdminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/status")),
				&status); err != nil {
				t.Fatal(err)
			}
			return status.Digest, status.Revision
		}
		for _, c := range []struct {
			name     string
			env      string
			args     []string
			revision string
		}{
			{"a roost alone", "", []string{"--roost", dir}, ""},
			{"a revision by flag", "", []string{"--roost", dir, "--roost-revision", "v1-2-gabc"}, "v1-2-gabc"},
			{"a revision by the environment", "env@1", []string{"--roost", dir}, "env@1"},
			{"the flag over the environment", "env@1", []string{"--roost", dir, "--roost-revision", "flag"}, "flag"},
		} {
			t.Run(c.name, func(t *testing.T) {
				if c.env != "" {
					t.Setenv("TYTO_ROOST_REVISION", c.env)
				}
				d, rev := named(t, "levels", c.args...)
				if d == nil || *d != digest {
					t.Errorf("status names roost digest %v, want %s", d, digest)
				}
				if c.revision == "" && rev != nil || c.revision != "" && (rev == nil || *rev != c.revision) {
					t.Errorf("status names roost revision %v, want %q", rev, c.revision)
				}
			})
		}
		t.Run("with no roost, status names none", func(t *testing.T) {
			if d, rev := named(t, "dmtf"); d != nil || rev != nil {
				t.Errorf("status names roost digest %v and revision %v, want neither", d, rev)
			}
		})
		t.Run("a roost whose content cannot be digested is refused", func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			odd := roostOf(t, nil)
			if err := os.Mkdir(filepath.Join(odd, "machines"), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(odd, "machines", "m.yaml"), 0o600); err != nil {
				t.Fatal(err)
			}
			const want = "tyto serve: --roost is refused: machines is not laid out as a roost: " +
				"an entry that is no file, directory or link\n"
			code, _, stderr := ranServe(t, "", "--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"), "--family", "dmtf",
				"--roost", odd, "--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			if code != 4 || stderr != want {
				t.Errorf("exit %d, stderr %q; want 4 and %q", code, stderr, want)
			}
		})
		t.Run("a revision with no roost, or one past its form, is a usage error", func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			for _, c := range []struct {
				args []string
				want string
			}{
				{[]string{"--roost-revision", "v1"}, "tyto serve: --roost-revision labels the roost: name it with --roost\n"},
				{[]string{"--roost", dir, "--roost-revision", "HUNTER2 two"},
					"tyto serve: --roost-revision is at most 128 bytes of printable ASCII, with no space\n"},
			} {
				code, _, stderr := ranServe(t, "", append([]string{"--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"),
					"--family", "dmtf", "--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0"}, c.args...)...)
				if code != 2 || stderr != c.want {
					t.Errorf("%q: exit %d, stderr %q; want 2 and %q", c.args, code, stderr, c.want)
				}
			}
		})
	})
}

// served is the captures a node's status names, read from its operator API at admin.
func served(t *testing.T, admin string) []operator.Captured {
	t.Helper()
	var status struct {
		Captures []operator.Captured `json:"captures"`
	}
	if err := json.Unmarshal([]byte(nodetest.AdminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/status")), &status); err != nil {
		t.Fatal(err)
	}
	return status.Captures
}

// capturedOf is the digest of the roost's sanitized capture name.
func capturedOf(t *testing.T, dir, name string) (string, error) {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return r.CaptureDigest(name)
}

// levelsServing has each bundle of the levels tree served from a sanitized capture of its own: b1 from lv1, b2 from lv2.
var levelsServing = []machines.Change{machines.Captured("levels", "lv1", "levels"),
	machines.CapturedOn("levels", "lv2", "levels", "l2"),
	machines.Replace(levelsSet+"L1.yaml", "captures: [{machine: levels}]", "captures: [{sanitized: lv1}]"),
	machines.Replace(levelsSet+"L2.yaml", "captures: [{machine: levels, on: [l2]}]", "captures: [{sanitized: lv2}]")}

const levelsSet = "platforms/levels/controllers/bmc/"

func TestServeCaptures(t *testing.T) {
	t.Run("T-ROOST-074", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		const set = levelsSet
		dir := machines.Crafted(t, levelsServing...)
		digest := func(name string) operator.Captured {
			d, err := capturedOf(t, dir, name)
			if err != nil {
				t.Fatal(err)
			}
			return operator.Captured{Name: name, Digest: d}
		}
		lv1, lv2 := digest("lv1"), digest("lv2")
		t.Run("status names the capture a node serves, and each it moves to, once, in the order served", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", "--roost", dir, "--platform", "levels", "--bundle", "b1", "--addr",
				"127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			if got := served(t, admin); !slices.Equal(got, []operator.Captured{lv1}) {
				t.Fatalf("status at b1 names %v, want %v", got, lv1)
			}
			n := listening{redfish, admin}
			nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			if got := served(t, admin); !slices.Equal(got, []operator.Captured{lv1, lv2}) {
				t.Errorf("status after b2 and back names %v, want %v then %v", got, lv1, lv2)
			}
		})
		t.Run("a capture is hashed once in a node's life: moving back to it keeps the digest it was taken with",
			func(t *testing.T) {
				own := machines.Crafted(t, levelsServing...)
				redfish, admin, _ := launched(t, "", "--roost", own, "--platform", "levels", "--bundle", "b1", "--addr",
					"127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
				first, err := capturedOf(t, own, "lv1")
				if err != nil {
					t.Fatal(err)
				}
				n := listening{redfish, admin}
				nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if err := os.WriteFile(filepath.Join(own, roostdir.SanitizedDir, "lv1", "added"), []byte("x"),
					0o600); err != nil {
					t.Fatal(err)
				}
				if now, err := capturedOf(t, own, "lv1"); err != nil || now == first {
					t.Fatalf("lv1 digests %s after the edit, %v; want it moved off %s", now, err, first)
				}
				nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
				got := served(t, admin)
				if len(got) != 2 || got[0] != (operator.Captured{Name: "lv1", Digest: first}) || got[1].Name != "lv2" {
					t.Errorf("status names %v, want lv1 at %s, then lv2", got, first)
				}
			})
		t.Run("a move to a capture that cannot be digested is refused, and status names what is served", func(t *testing.T) {
			odd := machines.Crafted(t, levelsServing...)
			if err := os.Symlink("capture.json", filepath.Join(odd, roostdir.SanitizedDir, "lv2", "HUNTER2")); err != nil {
				t.Fatal(err)
			}
			redfish, admin, _ := launched(t, "", "--roost", odd, "--platform", "levels", "--bundle", "b1", "--addr",
				"127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			nodetest.AdminWant(t, listening{redfish, admin}, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := served(t, admin); len(got) != 1 || got[0].Name != "lv1" {
				t.Errorf("status after the refused move names %v, want lv1 alone", got)
			}
		})
		t.Run("a capture as sanitize wrote it has its report's digest, and one tagged since its own", func(t *testing.T) {
			san := fixtures.SanitizedTree(t, fixtures.CaptureDir, machines.Named(t, "plain").Tree(t),
				fixtures.Tree{Seed: 7, Now: machines.Crawled, Family: "plain"})
			dir := roostOf(t, nil)
			c1 := filepath.Join(dir, roostdir.SanitizedDir, "c1")
			if err := os.CopyFS(c1, os.DirFS(san.Dir)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(filepath.Dir(san.Dir), "report.json"))
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				OutputSHA256 string `json:"outputSha256"`
			}
			if err := json.Unmarshal(data, &report); err != nil || len(report.OutputSHA256) != 64 {
				t.Fatalf("the report holds no output digest (%v)", err)
			}
			if got, err := capturedOf(t, dir, "c1"); err != nil || got != "sha256:"+report.OutputSHA256 {
				t.Errorf("CaptureDigest = %q, %v; want the report's, sha256:%s", got, err, report.OutputSHA256)
			}
			// A tag rewrites capture.json in place, and nothing else.
			tagged, err := os.ReadFile(filepath.Join(c1, "capture.json"))
			if err == nil {
				err = os.WriteFile(filepath.Join(c1, "capture.json"), append(tagged, '\n'), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := capturedOf(t, dir, "c1"); err != nil || got == "sha256:"+report.OutputSHA256 {
				t.Errorf("CaptureDigest after a tag = %q, %v; want it moved off the report's", got, err)
			}
		})
		t.Run("a node of a machine's file, or of a capture directory, names none", func(t *testing.T) {
			_, admin, _ := launched(t, "", "--roost", local.TestRoostDir(), "--platform", "levels", "--bundle", "b1",
				"--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			_, replayed, _ := launched(t, "", "--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"), "--roost", dir,
				"--family", "levels", "--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			for name, at := range map[string]string{"machine": admin, "directory": replayed} {
				if got := served(t, at); got != nil {
					t.Errorf("%s: status names %v, want no captures", name, got)
				}
			}
		})
		t.Run("a capture that cannot be digested is refused at its set, quoting no name", func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			odd := machines.Crafted(t, levelsServing...)
			if err := os.Symlink("capture.json", filepath.Join(odd, roostdir.SanitizedDir, "lv1", "HUNTER2")); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := ranServe(t, "", "--roost", odd, "--platform", "levels", "--bundle", "b1", "--addr",
				"127.0.0.1:0", "--admin-addr", "127.0.0.1:0")
			const want = "tyto serve: " + set + "L1.yaml is refused: the capture it names is missing or refused: " +
				"is not laid out as a roost\n"
			if code != 4 || stderr != want {
				t.Errorf("exit %d, stderr %q; want 4 and %q", code, stderr, want)
			}
		})
	})
}
