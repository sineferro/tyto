// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/machines"
)

func request(extra ...func(*author.Request)) author.Request {
	r := author.Request{Capture: "cap", Platform: "scaf"}
	for _, f := range extra {
		f(&r)
	}
	return r
}

func TestScaffoldGuards(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-015", func(t *testing.T) {
		scaffold := func(dir string, extra ...func(*author.Request)) error {
			_, err := author.Scaffold(t.Context(), request(append(extra, func(r *author.Request) { r.Roost = dir })...))
			return err
		}
		t.Run("a platform tree that is there already is refused, whatever it holds", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			writeFile(t, dir, "platforms/scaf/bundles/b2.yaml", "kept\n")
			if err := scaffold(dir); !errors.Is(err, author.ErrExists) {
				t.Fatalf("Scaffold = %v, want %v", err, author.ErrExists)
			}
			if got := written(t, dir); slices.Contains(got, "platforms/scaf/topology.yaml") ||
				slices.Contains(got, "platforms/scaf/bundles/b1.yaml") {
				t.Errorf("a refused scaffold wrote into the tree: %v", got)
			}
		})
		t.Run("a link in the way is not followed out of the roost", func(t *testing.T) {
			for _, c := range []struct {
				name, link string
				extra      func(*author.Request)
				want       error
			}{
				{"the platform tree", "platforms/scaf", nil, author.ErrExists},
				{"the platforms directory", "platforms", nil, author.ErrWrite},
				{"the machines directory", "machines", func(r *author.Request) { r.Machine = "mach" }, author.ErrWrite},
			} {
				t.Run(c.name, func(t *testing.T) {
					dir := authortest.Roost(t, "relay", "cap")
					outside := t.TempDir()
					at := filepath.Join(dir, c.link)
					if err := os.RemoveAll(at); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, at); err != nil {
						t.Fatal(err)
					}
					var extra []func(*author.Request)
					if c.extra != nil {
						extra = append(extra, c.extra)
					}
					if err := scaffold(dir, extra...); !errors.Is(err, c.want) {
						t.Errorf("Scaffold = %v, want %v", err, c.want)
					}
					if es, _ := os.ReadDir(outside); len(es) != 0 {
						t.Errorf("a scaffold wrote %d entries through the link, outside the roost", len(es))
					}
				})
			}
		})
		t.Run("a write that fails part way leaves the roost as it was found", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			held := filepath.Join(dir, "machines")
			if err := os.MkdirAll(held, 0o500); err != nil { //nolint:gosec // a directory needs its search bit to be read
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(held, 0o750) }) //nolint:gosec // so the test's directory can be removed
			before := written(t, dir)
			err := scaffold(dir, func(r *author.Request) { r.Machine = "mach" })
			if !errors.Is(err, author.ErrWrite) {
				t.Fatalf("Scaffold = %v, want %v", err, author.ErrWrite)
			}
			if after := written(t, dir); !slices.Equal(before, after) {
				t.Errorf("the roost holds %v, and held %v before", after, before)
			}
		})
	})

	t.Run("T-ROOST-016", func(t *testing.T) {
		scaffoldOf := func(t *testing.T, dir string) string {
			t.Helper()
			if _, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d: %s", code, said)
			}
			data, err := os.ReadFile(filepath.Join(dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		changed := func(t *testing.T, machine string, changes ...machines.Change) string {
			t.Helper()
			dir := authortest.Empty(t)
			authortest.CaptureOf(t, dir, machines.Crafted(t, changes...), machine, "cap")
			return dir
		}
		t.Run("a capture whose image its family's key does not read is refused", func(t *testing.T) {
			dir := changed(t, "relay",
				machines.Replace("machines/relay.yaml", "Version: RLY-ALPHA-STD-L1.img", "Version: unnamed"))
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf"})
			if !errors.Is(err, author.ErrKey) {
				t.Errorf("Scaffold = %v, want %v", err, author.ErrKey)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "platforms/scaf")); statErr == nil {
				t.Error("a refused scaffold left its tree")
			}
		})
		t.Run("a capture that shows the host off tags its entry so", func(t *testing.T) {
			off := changed(t, "plain", powerOf("Off"))
			if set := scaffoldOf(t, off); !strings.Contains(set, `hostPower: "off"`) {
				t.Errorf("the set of a capture of a host that is off does not say so:\n%s", set)
			}
			on := authortest.Roost(t, "plain", "cap")
			if set := scaffoldOf(t, on); strings.Contains(set, "hostPower") {
				t.Errorf("the set of a capture of a host that is on says its power:\n%s", set)
			}
		})
		t.Run("a system whose power is neither on nor off is bound to no host power", func(t *testing.T) {
			dir := changed(t, "plain", powerOf("PoweringOn"))
			if set := scaffoldOf(t, dir); strings.Contains(set, "host.power") {
				t.Errorf("the set binds a host power the capture does not show:\n%s", set)
			}
		})
	})

	t.Run("T-ROOST-018", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		list := filepath.Join(t.TempDir(), "deny")
		if err := os.WriteFile(list, []byte("RootService\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run("a denylist the capture is not clean by refuses it, as tyto capture verify does", func(t *testing.T) {
			_, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Denylist: list})
			if !errors.Is(err, author.ErrReport) {
				t.Errorf("Scaffold = %v, want %v", err, author.ErrReport)
			}
			_, err = author.Find(author.Request{Roost: dir, Capture: "cap", Denylist: list})
			if !errors.Is(err, author.ErrFinding) {
				t.Errorf("Find = %v, want %v", err, author.ErrFinding)
			}
			if _, err := os.Stat(filepath.Join(dir, "platforms/scaf")); err == nil {
				t.Error("a refused scaffold left its tree")
			}
		})
		t.Run("the same capture without it is read", func(t *testing.T) {
			if _, err := author.Find(author.Request{Roost: dir, Capture: "cap"}); err != nil {
				t.Errorf("Find = %v", err)
			}
		})
		t.Run("a list that is not there is refused as a usage error", func(t *testing.T) {
			for _, r := range []author.Request{{Denylist: "absent"}, {Waivers: "absent"}} {
				dir := authortest.Roost(t, "plain", "cap")
				r.Roost, r.Capture, r.Platform = dir, "cap", "scaf"
				r.Denylist, r.Waivers = filepath.Join(dir, r.Denylist), filepath.Join(dir, r.Waivers)
				r.Denylist, r.Waivers = cmpEmpty(r.Denylist, dir), cmpEmpty(r.Waivers, dir)
				if _, err := author.Scaffold(t.Context(), r); !errors.Is(err, author.ErrLists) {
					t.Errorf("Scaffold = %v, want %v", err, author.ErrLists)
				}
			}
		})
	})

	t.Run("T-ROOST-040", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "good")
		authortest.Capture(t, dir, "plain", "refused")
		if err := os.WriteFile(filepath.Join(dir, "captures/sanitized/refused/UNSANITIZED"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run("a refusal over every capture names the capture refused, and only it", func(t *testing.T) {
			_, err := author.Find(author.Request{Roost: dir})
			if !errors.Is(err, importer.ErrUnsanitized) || !strings.Contains(err.Error(), "refused") ||
				strings.Contains(err.Error(), "good") {
				t.Errorf("Find = %v, want %v naming the refused capture alone", err, importer.ErrUnsanitized)
			}
		})
		t.Run("the other capture alone is read", func(t *testing.T) {
			if _, err := author.Find(author.Request{Roost: dir, Capture: "good"}); err != nil {
				t.Errorf("Find = %v", err)
			}
		})
	})

	t.Run("T-ROOST-017", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		res, err := author.Scaffold(t.Context(), author.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
		if err != nil || !slices.Contains(res.Files, "machines/mach.yaml") {
			t.Fatalf("Scaffold = %v, %v", res, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "machines/mach.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := roost.ReadMachine(data)
		if err != nil {
			t.Fatalf("the machine does not read back: %v", err)
		}
		held := capturedBodies(t, dir, "cap")
		var got int
		for _, r := range m.Resources {
			var body any
			if err := r.Body.Decode(&body); err != nil {
				t.Fatalf("%s: %v", r.Path, err)
			}
			want, ok := held[r.Path]
			if !ok || jsonOf(t, body) != jsonOf(t, want) {
				t.Errorf("%s is written as %s, and the capture holds %s", r.Path, jsonOf(t, body), jsonOf(t, want))
			}
			got++
		}
		if got == 0 || got != len(held) {
			t.Errorf("the machine holds %d resources, the capture's JSON objects number %d", got, len(held))
		}
		style := m.Styles["bmc"]
		if style.ETag == nil || !style.ETag.Quoted || len(style.Headers) == 0 {
			t.Errorf("the style of the BMC is %+v, want the capture's ETag form and its headers", style)
		}
		t.Run("a node on the files answers with the capture's resource", func(t *testing.T) {
			addr, _ := serveAs(t, dir, "scaf")
			tlsConfig := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // a test node
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}}
			defer client.CloseIdleConnections()
			req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/redfish/v1/Systems/1", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth("admin", "admin-pw-1")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var served map[string]any
			if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || json.Unmarshal(body, &served) != nil {
				t.Fatalf("GET of the system answered %d", resp.StatusCode)
			}
			if want := held["/redfish/v1/Systems/1"].(map[string]any); served["SerialNumber"] != want["SerialNumber"] ||
				served["SerialNumber"] == nil {
				t.Errorf("the system's serial is %v, the capture's %v", served["SerialNumber"], want["SerialNumber"])
			}
		})
	})
}

// powerOf is the change that makes the plain machine's system answer the power state p.
func powerOf(p string) machines.Change {
	const held = "SerialNumber: PLAIN-SYS-0001\n      PowerState: "
	return machines.Replace("machines/plain.yaml", held+`"On"`, held+`"`+p+`"`)
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// capturedBodies are the JSON objects the capture name of the roost at dir answered, by path, which is what a machine of it
// holds.
func capturedBodies(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	r, err := roost.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	table, err := profile.Families(r.Families())
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := importer.ImportRoot(r.Dir(), name, importer.Options{Families: table})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for _, res := range s.Resources() {
		var v map[string]any
		if res.Defect == "" && json.Unmarshal(res.Body, &v) == nil && len(v) > 0 {
			out[strings.TrimSuffix(res.Path, "/")] = v
		}
	}
	return out
}

// cmpEmpty is the path p, or none where it is the roost's directory itself, which joining an empty name gives.
func cmpEmpty(p, dir string) string {
	if p == dir {
		return ""
	}
	return p
}

// A capture that records no family the roost holds is read by neither aid until the family is tagged on it, and the tag
// leaves its report verifying.
func TestTaggedFamily(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-041", func(t *testing.T) {
		for name, recorded := range map[string]string{"none": "", "a family the roost lacks": "gone"} {
			t.Run(name, func(t *testing.T) {
				dir := authortest.Empty(t)
				authortest.CaptureAs(t, dir, "relay", "cap", recorded)
				in := filepath.Join(dir, roost.SanitizedDir, "cap")
				if _, err := author.Find(author.Request{Roost: dir, Capture: "cap"}); !errors.Is(err, author.ErrFamily) {
					t.Errorf("before the tag: Find = %v, want %v", err, author.ErrFamily)
				}
				inRoost := func(r *author.Request) { r.Roost = dir }
				if _, err := author.Scaffold(t.Context(), request(inRoost)); !errors.Is(err, author.ErrFamily) {
					t.Errorf("before the tag: Scaffold = %v, want %v", err, author.ErrFamily)
				}
				if err := capture.Tag(map[string]string{"in": in, "family": "relayed"}); err != nil {
					t.Fatalf("Tag = %v", err)
				}
				env := sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}
				if err := sanitize.Verify(env, map[string]string{"in": in, "roost": dir}); exit.Code(err) != 0 {
					t.Errorf("capture verify after the tag = %v (exit %d), want 0", err, exit.Code(err))
				}
				if g, err := author.Find(author.Request{Roost: dir, Capture: "cap"}); err != nil || len(g) != 1 {
					t.Errorf("after the tag: Find = %v, %v; want the capture's gaps", g, err)
				}
				if res, err := author.Scaffold(t.Context(), request(inRoost)); err != nil ||
					!slices.Contains(res.Files, "platforms/scaf/topology.yaml") {
					t.Errorf("after the tag: Scaffold = %v, %v; want the tree", res, err)
				}
			})
		}
		t.Run("a family shaped like an address is scanned as every member is, and the report no longer verifies",
			func(t *testing.T) {
				dir := authortest.Empty(t)
				authortest.CaptureAs(t, dir, "relay", "cap", "")
				in := filepath.Join(dir, roost.SanitizedDir, "cap")
				if err := capture.Tag(map[string]string{"in": in, "family": "10.0.0.1"}); err != nil {
					t.Fatalf("Tag = %v", err)
				}
				env := sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}
				if err := sanitize.Verify(env, map[string]string{"in": in, "roost": dir}); exit.Code(err) != 1 {
					t.Errorf("capture verify = %v (exit %d), want a finding", err, exit.Code(err))
				}
				if _, err := author.Find(author.Request{Roost: dir, Capture: "cap"}); !errors.Is(err, author.ErrReport) {
					t.Errorf("Find = %v, want %v", err, author.ErrReport)
				}
			})
	})
}
