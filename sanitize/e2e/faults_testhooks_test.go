// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/testkit"
)

// atPoint runs f at each sanitize step named event, with its path, for the rest of the test.
func atPoint(t *testing.T, event string, f func(path string)) {
	t.Helper()
	hooks.OnSanitizeStep(func(step, path string) {
		if step == event {
			f(path)
		}
	})
	t.Cleanup(func() { hooks.OnSanitizeStep(nil) })
}

func hookedInputs(t *testing.T) {
	t.Run("a capture input is held against a capture run while it is sanitized, and let go after", func(t *testing.T) {
		in, _ := slimBuild(t)
		tries := 0
		var held []bool
		atPoint(t, "held", func(path string) {
			tries++
			f, err := os.Open(in)
			if err != nil {
				return
			}
			defer f.Close()
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			}
			held = append(held, err != nil && path == in)
		})
		sanitized(t, in, testKey)
		if tries == 0 || slices.Contains(held, false) {
			t.Errorf("the input was free to a capture run during the run: %d points, held %v", tries, held)
		}
		f, err := atrest.Lock(clock.Real(), in, true)
		if err != nil {
			t.Errorf("the input is still held after the run: %v", err)
		} else {
			f.Close()
		}
	})
}

func hookedDefaultOutput(t *testing.T) {
	capture, _ := slimBuild(t)
	key := keyFile(t, testKey)
	for _, c := range []struct {
		what, in, name string
		earlier        bool
	}{
		{"a capture, its destination made empty", capture, "capture", false},
		{"a capture, its destination made with a file", capture, "capture", true},
	} {
		t.Run("a destination made during the run: exit 5, it untouched, the output staged and marked, no map: "+c.what,
			func(t *testing.T) {
				waivers := slimWaivers(t)
				mapAt := filepath.Join(t.TempDir(), "map")
				repo := aRoost(t)
				dest := filepath.Join(repo, "captures", "sanitized", c.name)
				var staged string
				var made map[string]entry
				atPoint(t, "staged", func(path string) {
					staged = path
					if err := os.MkdirAll(dest, 0o700); err == nil && c.earlier {
						os.WriteFile(filepath.Join(dest, "kept"), []byte("an earlier output"), 0o600)
					}
					made = snapshot(t, dest)
				})
				r := runCommand(t, "--in", c.in, "--key", key, "--waivers", waivers, "--emit-map", mapAt, "--roost", repo)
				if r.code != 5 {
					t.Errorf("exited %d, want 5 (stderr %q)", r.code, r.stderr)
				}
				if staged == "" {
					t.Fatal("the run never reached its staged point")
				}
				sameSnapshot(t, "the destination made meanwhile", made, snapshot(t, dest))
				if absent(t, staged) {
					t.Fatal("the output is not left in staging")
				}
				if c.in == capture {
					line := readFile(t, filepath.Join(capture, "UNSANITIZED"))
					got, err := os.ReadFile(filepath.Join(staged, "UNSANITIZED"))
					if err != nil || string(got) != string(line) {
						t.Errorf("the output left in staging lacks its input's marker line (%v)", err)
					}
				}
				if !absent(t, mapAt) {
					t.Error("a run that exited 5 left its identity map")
				}
			})
	}
}

// The hooked cases run inside the subtests that name them, which the untagged build does not have.
func init() {
	hookedCases = map[string]func(*testing.T){"inputs": func(t *testing.T) {
		hookedInputs(t)
		ruleFileCredential(t)
	},
		"default output": func(t *testing.T) {
			hookedDefaultOutput(t)
			hookedStaging(t)
		}}
}

const pinnedDoc = "/redfish/v1/Schemas/RvPinned.v1_0_0.json"

// pin adds sums to the pinned public documents for the rest of the test.
func pin(t *testing.T, sums ...string) {
	t.Helper()
	hooks.OnSanitizePinned(sums)
	t.Cleanup(func() { hooks.OnSanitizePinned(nil) })
}

// pinnedShapes is a schema holding every shape the scan reports.
func pinnedShapes(title string) string {
	return `{"$schema": "http://json-schema.org/draft-07/schema#", "title": "#` + title + `", "MessageArgs":` +
		` ["0E:11:22:33:22:81", "203.0.113.228", "7c2e9a41-3b5d-4e6f-8a1b-2c3d4e5f2281", "ops@rv-pinned.example",` +
		` "0123456789abcdef0123456789abcdef01234567", "` + strings.Repeat("zQ7", 15) + `"]}`
}

// verifyLines are the places verify printed, as file and pointer.
func verifyLines(r ran) []string {
	var out []string
	for _, m := range regexp.MustCompile(`finding in ("[^"]*") at ("[^"]*")`).FindAllStringSubmatch(r.stderr, -1) {
		out = append(out, m[1]+" "+m[2])
	}
	slices.Sort(out)
	return out
}

// reportLines are a report's unwaived places as verify prints them; a kept original is sanitize's alone, which
// knows the originals.
func reportLines(rp wantReport) []string {
	var out []string
	for _, f := range rp.Findings {
		if !f.Waived && f.Kind != "kept" {
			out = append(out, strconv.Quote(f.File)+" "+strconv.Quote(f.Pointer))
		}
	}
	slices.Sort(out)
	return out
}

func init() {
	hookChecks["pinned documents"] = append(hookChecks["pinned documents"], func(t *testing.T) {
		t.Run("a pinned public document is not scanned; a changed one and a resource are", func(t *testing.T) {
			doc := pinnedShapes("RvPinned.v1_0_0.RvPinned")
			resource := `{"@odata.id": "/redfish/v1/Systems/1/Pinned", "MessageArgs": ["ops@rv-pinned.example", "` +
				strings.Repeat("zQ7", 15) + `"]}`
			pin(t, sum(doc), sum(resource))
			in := small(t, nil, jsonAt(pinnedDoc, doc), jsonAt(sys+"/Pinned", resource))
			out, _ := sanitized(t, in, testKey)
			report, file := reportOf(t, out), fileOf(t, out, pinnedDoc)
			sameBodies(t, in, out, pinnedDoc)
			if findingIn(report, file, func(reportFinding) bool { return true }) {
				t.Errorf("the pinned document has findings: %+v", report.Findings)
			}
			for i := range 2 {
				if f := placesIn(report, fileOf(t, out, sys+"/Pinned"), "/MessageArgs/"+strconv.Itoa(i)); len(f) != 1 {
					t.Errorf("a resource whose hash is listed: %+v at %d; want it scanned", f, i)
				}
			}
			v := runVerify(t, "--in", out)
			if v.code != 1 || strings.Contains(v.stderr, strconv.Quote(file)) {
				t.Errorf("verify exited %d, said %q; want the pinned document unscanned there too", v.code, v.stderr)
			}
			changed := pinnedShapes("RvPinned.v1_0_0.RvPinneD")
			cout, _ := sanitized(t, small(t, nil, jsonAt(pinnedDoc, changed)), testKey)
			for i := range 6 {
				if f := placesIn(reportOf(t, cout), fileOf(t, cout, pinnedDoc), "/MessageArgs/"+strconv.Itoa(i)); len(f) != 1 {
					t.Errorf("the document with one byte changed: %+v at %d; want each shape reported", f, i)
				}
			}
		})
	})

	hookChecks["rule files"] = append(hookChecks["rule files"], func(t *testing.T) {
		t.Run("verify takes the rule files sanitize took, and refuses an unknown one as sanitize does", func(t *testing.T) {
			const hash = "9e3779b97f4a7c15f39cc0605cedc236"
			in := small(t, nil, jsonAt(sys, `{"Oem": {"Rv": {"RvBuildHash": "`+hash+`"}}}`))
			out, r := sanitized(t, in, testKey, "--rules", "testvendor")
			want := []ruleFile{{"base", 6, shippedSum(t, "files/base.yaml")},
				{"testvendor", 1, shippedSum(t, "testfiles/testvendor.yaml")}}
			if got := reportOf(t, out).Rules; r.code != 0 || !slices.Equal(got, want) {
				t.Errorf("exited %d, rule files %+v; want 0 and %+v", r.code, got, want)
			}
			if v := runVerify(t, "--in", out, "--rules", "testvendor"); v.code != 0 {
				t.Errorf("verify with the same rule files exited %d (%q), want 0", v.code, v.stderr)
			}
			if v := runVerify(t, "--in", out); v.code != 0 {
				t.Errorf("verify with the report beside the output exited %d (%q), want the report's rule files taken", v.code,
					v.stderr)
			}
			if err := os.Remove(defaultReport(out)); err != nil {
				t.Fatal(err)
			}
			if v := runVerify(t, "--in", out); v.code != 1 || !strings.Contains(v.stderr, strconv.Quote(fileOf(t, out, sys))) {
				t.Errorf("verify without the rule files exited %d, said %q; want the hex value reported", v.code, v.stderr)
			}
			const unknown, verifyUnknown = "tyto capture sanitize: rule file rvnosuchvendor is unknown\n",
				"tyto capture verify: rule file rvnosuchvendor is unknown\n"
			if v := runVerify(t, "--in", out, "--rules", "rvnosuchvendor"); v.code != 2 ||
				!strings.HasSuffix(v.stderr, verifyUnknown) {
				t.Errorf("verify with an unknown rule file exited %d, said %q; want 2 and %q", v.code, v.stderr, verifyUnknown)
			}
			r = runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--rules", "rvnosuchvendor")
			if r.code != 2 || !strings.HasSuffix(r.stderr, unknown) {
				t.Errorf("sanitize with an unknown rule file exited %d, said %q; want 2 and %q", r.code, r.stderr, unknown)
			}
		})
	})

	hookChecks["rule files"] = append(hookChecks["rule files"], func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER23601")))
		run := func(name string) ran {
			return runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--rules", name)
		}
		t.Run("a shipped file that does not load is refused, quoting nothing it holds", func(t *testing.T) {
			const want = "tyto capture sanitize: rule file testrefused is refused\n"
			if r := run("testrefused"); r.code != 2 || !strings.HasSuffix(r.stderr, want) ||
				strings.Contains(strings.ToLower(r.stderr), "rvrefusedmark") {
				t.Errorf("exited %d, said %q; want 2 and %q", r.code, r.stderr, want)
			}
		})
		t.Run("a name no rule file may have is unknown, not refused", func(t *testing.T) {
			const want = "tyto capture sanitize: a rule file is unknown\n"
			if r := run("TestRefused"); r.code != 2 || !strings.HasSuffix(r.stderr, want) {
				t.Errorf("exited %d, said %q; want 2 and %q", r.code, r.stderr, want)
			}
		})
	})

	hookChecks["combined run"] = append(hookChecks["combined run"], combinedRun)
}

// combined is one capture holding each behaviour of the clean-capture fixes, with a finding of each kind.
func combined(t *testing.T) (string, []string) {
	t.Helper()
	const (
		serial = "RVSER24201"
		vm     = "/redfish/v1/Managers/1/VirtualMedia/CD1"
		msgURL = "/redfish/v1/Managers/1/Oem/RvMessages"
		token  = "Rv7kQ2mZ9xT4bN8cW1yL5pH3dF6gJ0sA2eU7iO9q"
	)
	doc := pinnedShapes("RvPinned.v1_0_0.RvPinned")
	err404 := "<html><body>unit " + serial + " mail ops@rv-combined.example</body></html>\n"
	gz := gzipped(t, []byte(`{"Oem": {"Rv": {"Note": "unit `+serial+` mail ops@rv-gz.example"}}}`), "")
	rs := []reply{
		okJSON(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "SerialNumber": "`+serial+`",`+
			` "HostName": "StandbyOffline", "Oem": {"Rv": {"Note": "seen 203.0.113.242 0E:11:22:33:24:21",`+
			` "Kex": ["curve25519-sha256@libssh.org"], "RvBuildHash": "9e3779b97f4a7c15f39cc0605cedc242"},`+
			` "`+serial+`": 1}}`),
		okJSON(sys+"/BootOptions/1", classify("UefiDevicePath", "PciRoot(0x0)/VenHw(9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2421)")),
		okJSON(pinnedDoc, doc),
		page(sys+"/404", 404, "text/html", err404),
		okJSON(manager, classify("FirmwareVersion", "4.10.25.42")),
		okJSON(sys+"/Rv", `{"Oem": {"Rv": {"Fw": "fw 4.10.25.42"}}}`),
		okJSON(inventory+"/BMC", `{"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory", "AdditionalVersions":`+
			` {"Bootloader": "203.0.113.42"}}`),
		okJSON(msgURL, `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Id": "RvMessages.1.0.0"}`),
		okJSON("/redfish/v1/Registries/RvMessages", `{"@odata.type": "#MessageRegistryFile.v1_1_0.MessageRegistryFile",`+
			` "Location": [{"Uri": "`+msgURL+`"}]}`),
		okJSON(vm, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "rvboot-42.iso",`+
			` "Image": "203.0.113.243/share/rvboot-42.iso"}`),
		encodedReply(sys+"/gz", "gzip", gz),
		encodedReply(sys+"/cut", "gzip", gz[:len(gz)-6]),
		okJSON(logEntry, logBody("closed /redfish/v1/SessionService/Sessions/5a5a5a5a0123456789abcdef01234567",
			"[Fan-1] speed low", "ops@rv-log.example")),
		okJSON(shapeSchema, `{"MessageArgs": ["0E:11:22:33:24:22"]}`),
	}
	rs = append(rs, taskReplies(token)...)
	in := handmade(t, rs, fetched("/redfish/v1/TaskService/Tasks/7", "/TaskMonitor",
		"/redfish/v1/TaskService/TaskMonitors/"+token))
	return in, []string{sum(doc)}
}

func combinedRun(t *testing.T) {
	in, sums := combined(t)
	pin(t, sums...)
	args := []string{"--rules", "testvendor", "--keep-logs"}
	out, r := sanitized(t, in, testKey, args...)
	report := reportOf(t, out)
	kinds := map[string]bool{}
	for _, f := range report.Findings {
		kinds[f.Kind] = true
	}
	if !kinds["scan"] || !kinds["kept"] || !kinds["notice"] || r.code != 1 {
		t.Fatalf("exited %d with findings %+v; want 1 and a finding of each kind", r.code, report.Findings)
	}
	v := runVerify(t, "--in", out, "--rules", "testvendor")
	if v.code != r.code || !slices.Equal(verifyLines(v), reportLines(report)) {
		t.Errorf("verify exited %d at %q; sanitize %d at %q", v.code, verifyLines(v), r.code, reportLines(report))
	}
	var lines []waiverLine
	for _, f := range report.Findings {
		lines = append(lines, waiverFor(f, "reviewed"))
	}
	w := writeTemp(t, "w.jsonl", waivers(lines...))
	if _, r := sanitized(t, in, testKey, append(args, "--waivers", w)...); r.code != 0 {
		t.Errorf("sanitize with its own waivers exited %d", r.code)
	}
	if v := runVerify(t, "--in", out, "--rules", "testvendor", "--waivers", w); v.code != 0 {
		t.Errorf("verify with sanitize's waivers exited %d: %q", v.code, v.stderr)
	}
	late := copyTree(t, out)
	d := openCapture(t, late)
	gi := lineOf(t, d, sys+"/gz")
	editBody(t, late, gi, func(b []byte) []byte {
		plain, err := gunzipped(b)
		if err != nil {
			t.Fatalf("the swept gzip body does not decode: %v", err)
		}
		return gzipped(t, bytes.Replace(plain, []byte(`"Note"`), []byte(`"Late": "0E:11:22:33:24:29", "Note"`), 1), "")
	})
	insertArray(t, late, pinnedDoc, "Late", []string{"0E:11:22:33:24:28"})
	editBody(t, late, lineOf(t, d, sys+"/404"), func(b []byte) []byte {
		return bytes.Replace(b, []byte("</body>"), []byte(" 0E:11:22:33:24:27</body>"), 1)
	})
	lv := runVerify(t, "--in", late, "--rules", "testvendor", "--waivers", w)
	if lv.code != 1 {
		t.Errorf("verify after shapes were planted exited %d, want 1", lv.code)
	}
	for _, u := range []string{sys + "/gz", pinnedDoc, sys + "/404"} {
		if !strings.Contains(lv.stderr, strconv.Quote(d.Requests[lineOf(t, d, u)].Body.File)) {
			t.Errorf("verify did not report the shape planted in %s: %q", u, lv.stderr)
		}
	}
}

// sameSecond makes every run of the test read one instant, as runs in one second do.
func sameSecond(t *testing.T) {
	t.Helper()
	hooks.OnSanitizeClock(clock.NewDriven(time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)))
	t.Cleanup(func() { hooks.OnSanitizeClock(nil) })
}

// hookedStaging holds what a run's staging leaves alone and leaves behind: another run's names in the same second,
// a file another put at its output, and on a late failure the output staged and marked with its report.
func hookedStaging(t *testing.T) {
	key := keyFile(t, testKey)
	named := func(name string) string {
		in := filepath.Join(outsideTrees(t), name)
		if err := os.Rename(small(t, nil, jsonAt("/redfish/v1", `{"@odata.id": "/redfish/v1"}`)), in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	t.Run("two default runs in one second land side by side, each with its report", func(t *testing.T) {
		sameSecond(t)
		repo := aRoost(t)
		a := runCommand(t, "--in", named("a"), "--key", key, "--roost", repo)
		b := runCommand(t, "--in", named("b"), "--key", key, "--roost", repo)
		if a.code != 0 || b.code != 0 {
			t.Fatalf("exits %d and %d, want 0 and 0 (stderr %q)", a.code, b.code, b.stderr)
		}
		ra := reportNamed(t, a, filepath.Join(repo, "captures", "sanitized", "a"))
		rb := reportNamed(t, b, filepath.Join(repo, "captures", "sanitized", "b"))
		if ra == rb || absent(t, ra) || absent(t, rb) {
			t.Errorf("reports %s and %s; want two, both kept", ra, rb)
		}
		for _, n := range []string{"a", "b"} {
			if absent(t, filepath.Join(repo, "captures", "sanitized", n)) {
				t.Errorf("%s did not land", n)
			}
		}
	})
	t.Run("every output is marked from where it is made until a clean run ends", func(t *testing.T) {
		// IPMI dumps are written in one step with no point of their own, so theirs is looked at once reported.
		for _, c := range []struct{ what, in, out, marker, at string }{
			{"a capture directory", named("c"), "capture-out", "capture-out/UNSANITIZED", "write"},
			{"IPMI dumps", ipmiDir(t, map[string]string{"fru": " Board Product : X\n"}), "ipmi-out", "ipmi-out/UNSANITIZED",
				"reported"},
		} {
			base := outsideTrees(t)
			marked := false
			atPoint(t, c.at, func(string) {
				_, err := os.Lstat(filepath.Join(base, c.marker))
				marked = marked || err == nil
			})
			r := runCommand(t, "--in", c.in, "--out", filepath.Join(base, c.out), "--key", key)
			hooks.OnSanitizeStep(nil)
			if r.code != 0 || !marked || !absent(t, filepath.Join(base, c.marker)) {
				t.Errorf("%s: exit %d, marked while written %v, marker after %v; want 0, true, gone", c.what, r.code, marked,
					!absent(t, filepath.Join(base, c.marker)))
			}
		}
	})
	t.Run("a failure after the report leaves the output staged and marked, its report kept, and no map", func(t *testing.T) {
		repo := aRoost(t)
		mapAt := filepath.Join(outsideTrees(t), "map")
		var staged string
		atPoint(t, "output", func(p string) {
			staged = p
			os.WriteFile(filepath.Join(mapAt, "identity-map.jsonl"), []byte("in the way"), 0o600)
		})
		r := runCommand(t, "--in", named("e"), "--key", key, "--emit-map", mapAt, "--roost", repo)
		if r.code != 5 {
			t.Fatalf("exited %d, want 5 (stderr %q)", r.code, r.stderr)
		}
		if absent(t, staged) || absent(t, filepath.Join(staged, "UNSANITIZED")) {
			t.Error("the output is not left staged and marked")
		}
		want := "tyto capture sanitize: output left in staging at " + staged + "\n"
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout %q does not say where the output is", r.stdout)
		}
		dest := filepath.Join(repo, "captures", "sanitized")
		if absent(t, reportNamed(t, r, dest)) || !absent(t, dest) || !absent(t, mapAt) {
			t.Error("the report is gone, the output moved, or the map left")
		}
	})
	t.Run("staging that cannot be written is the operator's to fix: exit 2, nothing left", func(t *testing.T) {
		repo := aRoost(t)
		atPoint(t, "output", func(p string) { os.Chmod(p, 0o500) })
		r := runCommand(t, "--in", named("f"), "--key", key, "--roost", repo)
		if r.code != 2 {
			t.Errorf("exited %d, want 2 (stderr %q)", r.code, r.stderr)
		}
		if got := entries(t, filepath.Join(repo, "captures", "raw")); len(got) != 0 {
			t.Errorf("staging holds %q", got)
		}
	})
}

// ruleFileCredential holds that a header a rule file names as a credential is redacted, and kept without that file.
func ruleFileCredential(t *testing.T) {
	t.Run("a header a rule file names as a credential is redacted, and kept as received without that file", func(t *testing.T) {
		// A short value is no secret to sweep, so only the header's rule redacts it; the long one echoes in a body.
		in := small(t, nil, jsonWith("/redfish/v1", `{"@odata.id": "/redfish/v1"}`, "X-Test-Credential", "ab"),
			jsonWith("/redfish/v1/Systems/1", `{"@odata.id": "/redfish/v1/Systems/1", "Description": "key vendorK3y8Qz"}`,
				"X-Test-Credential", "vendorK3y8Qz"))
		for _, c := range []struct {
			rules      []string
			want, echo string
		}{
			{[]string{"--rules", "testcredential"}, "<redacted:2> <redacted:12>", "key <redacted:12>"},
			{nil, "ab vendorK3y8Qz", "key vendorK3y8Qz"},
		} {
			out, _ := sanitized(t, in, testKey, c.rules...)
			var got []string
			for _, url := range []string{"/redfish/v1", "/redfish/v1/Systems/1"} {
				for _, h := range headersAt(t, out, url) {
					if h[0] == "X-Test-Credential" {
						got = append(got, h[1])
					}
				}
			}
			echo := stringAt(t, bodyFor0(t, out, "/redfish/v1/Systems/1"), "/Description")
			if strings.Join(got, " ") != c.want || echo != c.echo {
				t.Errorf("with %q X-Test-Credential became %q and its echo %q, want %q and %q", c.rules, got, echo, c.want,
					c.echo)
			}
		}
	})
}

// A clean default output loses its marker and moves to its destination; a run that fails after the marker came off,
// by a panic before or after the move, leaves the output in staging, marked.
func TestMarkedAgainOnFailure(t *testing.T) {
	for _, at := range []string{"", "staged", "promoted"} {
		t.Run("a panic at "+at, func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, `{"Name": "clean"}`))
			repo := aRoost(t)
			dest := filepath.Join(repo, "captures", "sanitized", filepath.Base(in))
			var staged string
			t.Cleanup(func() { hooks.OnSanitizeStep(nil) })
			hooks.OnSanitizeStep(func(step, path string) {
				if step == "staged" {
					staged = path
				}
				if step == at {
					panic("injected")
				}
			})
			r := runCommand(t, "--in", in, "--key", keyFile(t, testKey), "--roost", repo)
			if at == "" {
				if r.code != 0 || absent(t, dest) || hasMarker(dest) {
					t.Errorf("a clean run: exit %d (%q); want its output at its destination, unmarked", r.code, r.stderr)
				}
				return
			}
			if r.code != 5 || !absent(t, dest) {
				t.Errorf("exit %d; want 5, the destination left empty", r.code)
			}
			if staged == "" || !hasMarker(staged) {
				t.Errorf("the output is not left in staging, marked (%q)", staged)
			}
			reportStaged(t, r, staged, dest)
		})
	}
}

// A clean output whose emptied staging directory cannot be removed has still moved: the run exits 0, its output at
// its destination, unmarked; a run that fails after moves it back into that directory, marked, unless something
// was written there since, which it never replaces. The report is named apart, so its own move is not what fails.
func TestPromotedWithStagingLeft(t *testing.T) {
	for _, c := range []struct{ fails, written bool }{{false, false}, {true, false}, {true, true}} {
		fails := c.fails
		t.Run(fmt.Sprintf("a failure after %v, a file written there %v", c.fails, c.written), func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, `{"Name": "clean"}`))
			repo := aRoost(t)
			dest := filepath.Join(repo, "captures", "sanitized", filepath.Base(in))
			var staged string
			hooks.OnSanitizeStep(func(step, path string) {
				if step == "staged" {
					staged = path
					testkit.Must(t, os.Chmod(filepath.Dir(path), 0o500))
				}
				if step == "promoted" && c.written {
					testkit.Must(t, os.WriteFile(filepath.Join(staged, "capture.json"), []byte("held\n"), 0o600))
				}
				if step == "promoted" && fails {
					panic("injected")
				}
			})
			t.Cleanup(func() {
				hooks.OnSanitizeStep(nil)
				if staged != "" {
					os.Chmod(filepath.Dir(staged), 0o700)
				}
			})
			r := runCommand(t, "--in", in, "--key", keyFile(t, testKey), "--roost", repo, "--report",
				filepath.Join(t.TempDir(), "report.json"))
			if !fails && (r.code != 0 || absent(t, dest) || hasMarker(dest)) {
				t.Errorf("exit %d (%q); want 0, the output at its destination, unmarked", r.code, r.stdout)
			}
			if fails && !c.written && (r.code != 5 || !absent(t, dest) || !hasMarker(staged)) {
				t.Errorf("exit %d (%q); want 5, the output back in staging, marked", r.code, r.stdout)
			}
			if c.written && (r.code != 5 || string(readFile(t, filepath.Join(staged, "capture.json"))) != "held\n" ||
				!strings.Contains(r.stdout, "could not be moved back")) {
				t.Errorf("exit %d (%q); want 5, what was written in staging kept, the move back refused", r.code, r.stdout)
			}
		})
	}
}

// A run that fails before its outputs stay takes the metrics output away with its marker; a clean run that fails
// after the metrics output lost its marker leaves it marked again, alone or beside a capture, whose own output is
// marked again too.
func TestMetricsMarkedAgainOnFailure(t *testing.T) {
	for _, at := range []string{"reported", "metrics unmarked"} {
		for _, capture := range []bool{false, true} {
			t.Run(at+", beside a capture "+strconv.FormatBool(capture), func(t *testing.T) {
				parent := t.TempDir()
				out, capOut := filepath.Join(parent, "metrics.prom"), filepath.Join(parent, "capture")
				args := []string{"--metrics", writeTemp(t, "metrics.prom", "# TYPE x gauge\nx 1\n"), "--metrics-out", out,
					"--key", keyFile(t, testKey), "--report", filepath.Join(parent, "report.json")}
				if capture {
					args = append(args, "--in", small(t, nil, jsonAt(sys, `{"Name": "clean"}`)), "--out", capOut)
				}
				fired := false
				atPoint(t, at, func(string) { fired = true; panic("injected") })
				r := runCommand(t, args...)
				if !fired || r.code != 5 {
					t.Fatalf("exit %d (%q), the fault fired %v; want 5 after the fault", r.code, r.stderr, fired)
				}
				if at == "reported" {
					if got := entries(t, parent); len(got) != 0 {
						t.Errorf("the run left %q", got)
					}
					return
				}
				if info, err := os.Lstat(marker.Beside(out)); err != nil || !info.Mode().IsRegular() {
					t.Errorf("the metrics output is not marked again: %v", err)
				}
				if capture && !hasMarker(capOut) {
					t.Error("the capture's output is not marked again")
				}
			})
		}
	}
}

// A panic anywhere in verify, its settings and rule files included, says no more than that the run failed.
func TestVerifyPanicIsInternal(t *testing.T) {
	atPoint(t, "verify", func(string) { panic("injected") })
	if v := runVerify(t, "--in", small(t, nil, jsonAt(sys, `{"Name": "clean"}`))); v.code != 5 ||
		v.stderr != "tyto capture verify: internal error\n" {
		t.Errorf("exit %d (%q); want 5, internal error", v.code, v.stderr)
	}
}

// reportStaged holds that a run whose move was undone left its report beside the staged output, and named it there.
func reportStaged(t *testing.T, r ran, staged, dest string) {
	t.Helper()
	report, moved := staged+".sanitize-report.json", dest+".sanitize-report.json"
	if absent(t, report) || !absent(t, moved) {
		t.Errorf("the report is not back at %s alone", report)
	}
	if strings.Contains(r.stdout, moved) {
		t.Errorf("stdout %q names the report at %s, where it no longer is", r.stdout, moved)
	}
}

// withBudget sets the run's budget of decoded bytes for the rest of the test.
func withBudget(t *testing.T, n int64) {
	t.Helper()
	hooks.OnSanitizeDecodeBudget(n)
	t.Cleanup(func() { hooks.OnSanitizeDecodeBudget(0) })
}

// smallCap is the cap on a decoded body the budget cases run under, past the bytes the first pass holds.
const smallCap = 4 << 20

// withBodyCap sets the most a body decodes to for the rest of the test.
func withBodyCap(t *testing.T, n int64) {
	t.Helper()
	hooks.OnSanitizeBodyCap(n)
	t.Cleanup(func() { hooks.OnSanitizeBodyCap(0) })
}

func decodeBudget(t *testing.T) {
	t.Run("bodies decoding past the run's budget stay opaque, and each body is decoded a bounded number of times",
		func(t *testing.T) {
			head := `{"Note": "ops@rv-cap.example `
			at := gzipped(t, append(append([]byte(head), bytes.Repeat([]byte("z"), smallCap-len(head)-2)...), `"}`...), "")
			budget := int64(smallCap + smallCap/2)
			withBudget(t, budget)
			withBodyCap(t, smallCap)
			var rs []reply
			for i := range 3 {
				rs = append(rs, encodedReply(sys+"/big"+strconv.Itoa(i), "gzip", at))
			}
			in := handmade(t, rs)
			hooks.ResetSanitizeWork()
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			out, r := sanitized(t, in, testKey)
			runtime.ReadMemStats(&after)
			work := hooks.SanitizeWorkDone("decoded")
			if grown, bound := after.TotalAlloc-before.TotalAlloc, 256<<20+256*(treeSize(t, in)+smallCap); grown > bound {
				t.Errorf("%d bytes allocated, bound %d", grown, bound)
			}
			if work < smallCap || work > 8*budget {
				t.Errorf("%d bytes inflated; want the decoded body read a few times and no more", work)
			}
			report := reportOf(t, out)
			first := fileOf(t, out, sys+"/big0")
			if r.code != 1 || noticed(report, first, "encoded") || !findingIn(report, first, func(f reportFinding) bool {
				return f.Matcher == "email"
			}) {
				t.Errorf("exit %d, findings %+v; want the body within the budget decoded and scanned", r.code, report.Findings)
			}
			v := runVerify(t, "--in", out)
			for _, u := range []string{sys + "/big1", sys + "/big2"} {
				if !noticed(report, fileOf(t, out, u), "encoded") {
					t.Errorf("%s past the budget has no encoded notice", u)
				}
				sameBodies(t, in, out, u)
				if !strings.Contains(v.stderr, fileOf(t, out, u)) {
					t.Errorf("verify does not report %s: %q", u, v.stderr)
				}
			}
			if v.code != 1 || !strings.Contains(v.stderr, first) {
				t.Errorf("verify exited %d (%q); want the same findings", v.code, v.stderr)
			}
		})
	t.Run("once the budget is spent, bodies past the cap are not inflated again", func(t *testing.T) {
		budget := int64(2 * smallCap)
		withBudget(t, budget)
		withBodyCap(t, smallCap)
		bomb := gzipped(t, append(append([]byte(`{"Note": "`), bytes.Repeat([]byte("a"), smallCap)...), `"}`...), "")
		var rs []reply
		for i := range 8 {
			rs = append(rs, encodedReply(sys+"/bomb"+strconv.Itoa(i), "gzip", bomb))
		}
		hooks.ResetSanitizeWork()
		out, r := sanitized(t, handmade(t, rs), testKey)
		// The budget is spent once settling the input and once settling the output as verify does.
		if work := hooks.SanitizeWorkDone("decoded"); work < 2*budget || work > 2*(budget+smallCap) {
			t.Errorf("%d bytes inflated for a budget of %d", work, budget)
		}
		if n := len(reportOf(t, out).Findings); r.code != 1 || n != 8 {
			t.Errorf("exit %d, %d findings; want one encoded notice each", r.code, n)
		}
	})
}

// budgetEdge holds that sanitize's scan settles the budget on its output as verify does, and reports a body the
// input settled otherwise.
func budgetEdge(t *testing.T) {
	t.Run("the budget is settled on the output as verify settles it; a body the input settled otherwise is reported",
		func(t *testing.T) {
			grows := []byte(`{"Note": "see http://rvab.example/ and http://rvcd.example/"}`)
			shrinks := []byte(`{"Note": "see http://rvuser:rvpassw0rdlong1234567890@198.51.100.7/"}`)
			plain := []byte(`{"Note": "nothing here"}`)
			run := func(first []byte, budget int) (string, ran) {
				withBudget(t, int64(budget))
				in := handmade(t, []reply{encodedReply(sys+"/a", "gzip", gzipped(t, first, "")),
					encodedReply(sys+"/b", "gzip", gzipped(t, plain, ""))})
				return sanitized(t, in, testKey)
			}
			out, r := run(grows, len(grows)+len(plain))
			if !noticed(reportOf(t, out), fileOf(t, out, sys+"/b"), "encoded") || r.code != 1 {
				t.Errorf("a body the output cannot fit: exit %d, findings %+v; want its encoded notice", r.code,
					reportOf(t, out).Findings)
			}
			sameVerdict(t, out, r)
			out, r = run(shrinks, len(shrinks)+len(plain)-1)
			if !noticed(reportOf(t, out), fileOf(t, out, sys+"/b"), "encoded") || r.code != 1 {
				t.Errorf("a body the input could not fit: exit %d, findings %+v; want its encoded notice", r.code,
					reportOf(t, out).Findings)
			}
			out, r = run(grows, 4*(len(grows)+len(plain)))
			if r.code != 0 {
				t.Errorf("bodies within the budget exited %d, want 0", r.code)
			}
			sameVerdict(t, out, r)
		})
}

// codedPinned holds that a coded document is pinned by its decoded bytes.
func codedPinned(t *testing.T) {
	t.Run("a coded pinned document matches by its decoded bytes, not its coded ones", func(t *testing.T) {
		doc := []byte(`{"$schema": "http://json-schema.org/draft-07/schema#", "title": "#RvPinned.v1_0_0",` +
			` "x": "0E:11:22:33:44:b1"}`)
		coded := gzipped(t, doc, "")
		for _, c := range []struct {
			sum  string
			want int
		}{{sum(string(doc)), 0}, {sum(string(coded)), 1}} {
			hooks.OnSanitizePinned([]string{c.sum})
			out, r := sanitized(t, handmade(t, []reply{encodedReply(shapeSchema, "gzip", coded)}), testKey)
			hooks.OnSanitizePinned(nil)
			if r.code != c.want {
				t.Errorf("pinned by %s: exit %d, want %d (findings %+v)", c.sum[:8], r.code, c.want, reportOf(t, out).Findings)
			}
		}
	})
}

func init() {
	hookChecks["decode budget"] = append(hookChecks["decode budget"], decodeBudget, budgetEdge)
	hookChecks["pinned documents"] = append(hookChecks["pinned documents"], codedPinned)
}

// inflatedOnce holds that each coded body is inflated once in each pass that reads bodies.
func inflatedOnce(t *testing.T) {
	t.Run("each coded body is inflated once a pass", func(t *testing.T) {
		doc := []byte(`{"Note": "` + strings.Repeat("rv inflated once ", 4000) + `"}`)
		in := handmade(t, []reply{encodedReply(sys, "gzip", gzipped(t, doc, ""))})
		hooks.ResetSanitizeWork()
		sanitized(t, in, testKey)
		// The collector reads bodies twice, the writer once and the scan twice.
		if work := hooks.SanitizeWorkDone("decoded"); work < int64(len(doc)) || work > 5*int64(len(doc)) {
			t.Errorf("%d bytes inflated for a body of %d", work, len(doc))
		}
	})
}

func init() { hookChecks["decode budget"] = append(hookChecks["decode budget"], inflatedOnce) }
