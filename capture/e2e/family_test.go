// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// writeFamily writes the family called name into the roost at dir: a family over the DMTF baseline holding body.
func writeFamily(t *testing.T, dir, name, body string) {
	t.Helper()
	family := "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n" + body
	if err := os.WriteFile(filepath.Join(dir, "families", name+".yaml"), []byte(family), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFamilySeeds(t *testing.T) {
	t.Run("--family adds the named family's seeds, and no other family's", func(t *testing.T) {
		dir := aRoost(t)
		writeFamily(t, dir, "acme", "seeds: [/redfish/v1/Oem/Acme]\n")
		writeFamily(t, dir, "globex", "seeds: [/redfish/v1/Oem/Globex]\n")
		want := reqs(wholeRun(session1))
		i := slices.IndexFunc(want, func(r stubbmc.Req) bool { return r.Target == "/redfish/v1/JsonSchemas" })
		want = slices.Insert(want, i+1, stubbmc.Req{Method: "GET", Target: "/redfish/v1/Oem/Acme"})
		withCredentials(t)
		b := serve(t, nil)
		args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", filepath.Join(t.TempDir(), "out"), "--no-probes",
			"--roost", dir, "--family", "acme")
		if got := command(t, args...); got.code != 0 {
			t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		if err := stubbmc.Exactly(b.Log(), want); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a family that neither tyto nor the roost holds is a usage error, with nothing sent", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		for name, args := range map[string][]string{"no roost": {"--family", "acme"},
			"another family's roost": {"--family", "acme", "--roost", aRoost(t)}} {
			t.Run(name, func(t *testing.T) {
				usage(t, cliArgs(t, "https://"+b.Addr(), "plat", append([]string{"--out", out}, args...)...)...)
			})
		}
		nothingReached(t, b, out)
	})
	t.Run("a family's relay name picks the relay systems, and a family without one takes none", func(t *testing.T) {
		withCredentials(t)
		dir := aRoost(t)
		writeFamily(t, dir, "relayed", "fingerprint: {controllers: {rly: {nameContains: RELAY_}}}\n")
		writeFamily(t, dir, "plain", "")
		// The first GPU is taken where no relay is named, and the relay's own where one is.
		const first, relays = "/redfish/v1/Systems/10/Processors/GPU_A", "/redfish/v1/Systems/1/Processors/ACC_1"
		probed := map[string][]string{}
		for _, family := range []string{"relayed", "plain", ""} {
			b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0")
			out := filepath.Join(t.TempDir(), "out")
			args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--pass2", "none", "--roost", dir)
			if family != "" {
				args = append(args, "--family", family)
			}
			if got := command(t, args...); got.code != 0 {
				t.Fatalf("%q: command exited %d, want 0 (stderr %q)", family, got.code, got.stderr)
			}
			d, err := capdir.Open(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range d.Probes {
				probed[family] = append(probed[family], string(p.ID)+" "+p.Target)
			}
			d.Close()
		}
		for family, want := range map[string]string{"relayed": relays, "plain": first, "": first} {
			if !slices.Contains(probed[family], "processor-expand-3 "+want) {
				t.Errorf("family %q probed %q; want the expand of %s", family, probed[family], want)
			}
		}
	})
	t.Run("a family with a bad seed refuses the roost, though another family is the one asked for", func(t *testing.T) {
		withCredentials(t)
		dir := aRoost(t)
		writeFamily(t, dir, "acme", "seeds: [/redfish/v1/Oem/Acme]\n")
		writeFamily(t, dir, "bad", "seeds: ['/redfish/v1/x?q=1']\n")
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--roost", dir, "--family", "acme")...)
		refusedFor(t, got, 4, "is not a valid family: a seed the crawl would not fetch")
		nothingReached(t, b, out)
	})
	t.Run("the family is recorded, and the roost is not", func(t *testing.T) {
		withCredentials(t)
		dir := aRoost(t)
		writeFamily(t, dir, "acme", "seeds: [/redfish/v1/Oem/Acme]\n")
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--roost", dir, "--family", "acme")
		if got := command(t, args...); got.code != 0 {
			t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		if c := captured(t, out); c.Family != "acme" {
			t.Errorf("capture.json records family %q; want acme", c.Family)
		}
	})
}
