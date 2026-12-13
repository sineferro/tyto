// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unkeyed runs tyto capture sanitize on in with no key at all, and requires an output.
func unkeyed(t *testing.T, in string, extra ...string) (string, ran) {
	t.Helper()
	withoutTytoEnv(t)
	out := filepath.Join(t.TempDir(), "sanitized")
	r := runSanitize(t, append([]string{"--in", in, "--out", out}, extra...)...)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("tyto capture sanitize with no key exited %d, want an output (stderr %q)", r.code, r.stderr)
	}
	return out, r
}

// unkeyedPair is sanitizePair with no key: tyto record sanitize, or capture sanitize when parts names the capture.
func unkeyedPair(t *testing.T, in string, parts []string, extra ...string) (string, ran) {
	t.Helper()
	withoutTytoEnv(t)
	out := filepath.Join(t.TempDir(), "sanitized")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--report", filepath.Join(out, "report.json")}
	for _, p := range parts {
		args = append(args, partArgs(in, out, p)...)
	}
	r := runTraced(t, append(args, extra...)...)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("a run with no key exited %d, want outputs (stderr %q)", r.code, r.stderr)
	}
	return out, r
}

// ownKey is what a run that draws a key of its own logs.
const ownKey = `"msg":"sanitizing with a key of its own"`

func TestEphemeralKey(t *testing.T) {
	in, m := slimBuild(t)
	din := openCapture(t, in)
	const mac, serial = "02:00:00:A1:B2:C3", "S-PLANTED-0002"

	t.Run("a run with no key sanitizes: no planted value is left", func(t *testing.T) {
		requireAllFound(t, m, in)
		out, r := unkeyed(t, in, "--keep-logs")
		all := withoutNames(t, withReport(t, out))
		for name := range files(t, out) {
			all["(name) "+name] = []byte(name)
		}
		all["(stdout)"], all["(stderr)"] = []byte(r.stdout), []byte(r.stderr)
		if hits := found(t, m, all); len(hits) > 0 {
			t.Errorf("planted values remain: %v", hits)
		}
		if strings.Count(r.stderr, ownKey) != 1 {
			t.Errorf("stderr %q does not say, once, that the run sanitizes with a key of its own", r.stderr)
		}
		_, got := pair(t, m, din, openCapture(t, out), mac, "/MACAddress")
		if got == mac || len(got) != len(mac) {
			t.Errorf("the MAC became %q, want a pseudonym of its length", got)
		}
	})

	t.Run("two runs with no key give different pseudonyms for one original", func(t *testing.T) {
		a, _ := unkeyed(t, in, "--keep-logs")
		b, _ := unkeyed(t, in, "--keep-logs")
		da, db := openCapture(t, a), openCapture(t, b)
		for _, c := range [][2]string{{mac, "/MACAddress"}, {serial, "/SerialNumber"}, {"plantedhost", "/HostName"}} {
			_, va := pair(t, m, din, da, c[0], c[1])
			_, vb := pair(t, m, din, db, c[0], c[1])
			if va == vb {
				t.Errorf("%q became %q in both runs", c[0], va)
			}
		}
		if maps.EqualFunc(files(t, a), files(t, b), bytes.Equal) {
			t.Error("two runs with no key wrote the same files")
		}
	})

	t.Run("within one run an original has one pseudonym wherever it stands", func(t *testing.T) {
		out, _ := unkeyed(t, in, "--keep-logs")
		dout := openCapture(t, out)
		for _, value := range []string{mac, serial, "plantedhost"} {
			seen := map[string]bool{}
			for _, p := range positions(t, m, value) {
				if !strings.HasPrefix(p.File, "bodies/") || p.Key {
					continue
				}
				i := fileLine(t, din, p.File)
				if stringAt(t, bodyAt(t, din, i), p.Pointer) == value {
					seen[stringAt(t, bodyAt(t, dout, i), p.Pointer)] = true
				}
			}
			if len(seen) != 1 {
				t.Errorf("%q has %d pseudonyms in one run, want 1", value, len(seen))
			}
		}
	})

	t.Run("an explicit key still gives the same output in every run", func(t *testing.T) {
		a, ra := sanitized(t, in, testKey, "--keep-logs")
		b, _ := sanitized(t, in, testKey, "--keep-logs")
		if !maps.EqualFunc(files(t, a), files(t, b), bytes.Equal) {
			t.Error("two runs with one key differ")
		}
		if strings.Contains(ra.stderr, ownKey) {
			t.Errorf("a run with a key says it has one of its own: %q", ra.stderr)
		}
		u, _ := unkeyed(t, in, "--keep-logs")
		if maps.EqualFunc(files(t, a), files(t, u), bytes.Equal) {
			t.Error("a run with no key wrote what a run with a key writes")
		}
	})

	t.Run("record sanitize with no key sanitizes the trace and the metrics with one mapping", func(t *testing.T) {
		tin, tm := tracePlanted(t, hostAuthority)
		mapDir := filepath.Join(t.TempDir(), "map")
		out, r := unkeyedPair(t, tin, []string{partTrace, partMetrics}, "--emit-map", mapDir, "--keep-logs")
		for _, v := range [][2]string{{"serial", plantedSerial}, {"mac", plantedMAC}, {"name", plantedHost}} {
			agrees(t, tm, outsOf(out, partTrace, partMetrics), mapDir, v[0], v[1])
		}
		if strings.Count(r.stderr, ownKey) != 1 {
			t.Errorf("stderr %q does not say, once, that the run sanitizes with a key of its own", r.stderr)
		}
	})

	t.Run("--map-in with no key is refused as a usage error, in fixed words", func(t *testing.T) {
		withoutTytoEnv(t)
		mapDir := filepath.Join(t.TempDir(), "map")
		sanitized(t, in, testKey, "--keep-logs", "--emit-map", mapDir)
		const want = "tyto capture sanitize: --map-in requires --key\n"
		if r := runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "o"), "--map-in", mapDir); r.code != 2 ||
			r.stderr != want {
			t.Errorf("exited %d (stderr %q), want 2 and %q", r.code, r.stderr, want)
		}
		const wantRecord = "tyto record sanitize: --map-in requires --key\n"
		if r := runCommand(t, "--trace", t.TempDir(), "--trace-out", filepath.Join(t.TempDir(), "o"), "--map-in",
			mapDir); r.code != 2 || r.stderr != wantRecord {
			t.Errorf("record sanitize exited %d (stderr %q), want 2 and %q", r.code, r.stderr, wantRecord)
		}
		if r := runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "o"), "--map-in", mapDir, "--key",
			keyFile(t, testKey)); r.code != 0 && r.code != 1 {
			t.Errorf("--map-in with a key exited %d (stderr %q)", r.code, r.stderr)
		}
	})
}
