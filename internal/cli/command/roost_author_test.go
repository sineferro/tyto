// SPDX-License-Identifier: BSD-3-Clause

package command_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/machines"
)

// run is tyto with args in the environment environ lists, and what it exited with, printed and said.
func run(args []string, environ ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = command.Run(context.Background(), args, environ, strings.NewReader(""), &out, &errs)
	return code, out.String(), errs.String()
}

func TestRoostAuthoringAids(t *testing.T) {
	t.Run("T-ROOST-009", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		code, stdout, stderr := run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"})
		if code != int(exit.OK) || stderr != "tyto roost scaffold: relay satellite at L1: the level its answer gives, as "+
			"the family's key reads it\n" {
			t.Fatalf("scaffold exited %d, saying %q", code, stderr)
		}
		for _, want := range []string{"platforms/scaf/topology.yaml", "platforms/scaf/controllers/satellite/L1.yaml"} {
			if !strings.Contains(stdout, want+"\n") {
				t.Errorf("scaffold printed %q, which does not name %s", stdout, want)
			}
		}
		if code, _, stderr := run([]string{"roost", "check", dir}); code != 0 {
			t.Errorf("roost check exited %d on what scaffold wrote: %s", code, stderr)
		}
		code, stdout, stderr = run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"})
		if code != int(exit.Policy) || stdout != "" || stderr != "tyto roost scaffold: a file to write is there already\n" {
			t.Errorf("a second scaffold exited %d, printing %q and saying %q", code, stdout, stderr)
		}
	})

	t.Run("T-ROOST-013", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		code, stdout, stderr := run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf",
			"--machine", "mach"})
		if code != int(exit.OK) || !strings.Contains(stdout, "machines/mach.yaml\n") {
			t.Fatalf("scaffold exited %d, printing %q and saying %q", code, stdout, stderr)
		}
		if code, _, stderr := run([]string{"roost", "check", dir}); code != 0 {
			t.Errorf("roost check exited %d on a scaffold with a machine: %s", code, stderr)
		}
	})

	t.Run("T-ROOST-010", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		for _, c := range []struct {
			name    string
			args    []string
			environ []string
			want    int
		}{
			{"no capture", []string{"--platform", "scaf"}, nil, int(exit.Usage)},
			{"no platform tree", []string{"--capture", "cap"}, nil, int(exit.Usage)},
			{"a platform tree that is no id", []string{"--capture", "cap", "--platform", "../x"}, nil, int(exit.Usage)},
			{"a flag it does not have", []string{"--capture", "cap", "--platform", "scaf", "--force"}, nil, int(exit.Usage)},
			{"an argument", []string{"--capture", "cap", "--platform", "scaf", "extra"}, nil, int(exit.Usage)},
			{"a capture the roost does not hold", []string{"--capture", "absent", "--platform", "scaf"}, nil, int(exit.Usage)},
			{"a roost that is not there", []string{"--capture", "cap", "--platform", "scaf", "--roost", filepath.Join(dir, "no")},
				nil, int(exit.Usage)},
			{"a roost from the environment, written", []string{"--capture", "cap", "--platform", "from-env"},
				[]string{"TYTO_ROOST=" + dir}, int(exit.OK)},
		} {
			t.Run(c.name, func(t *testing.T) {
				args := append([]string{"roost", "scaffold"}, c.args...)
				if !strings.Contains(strings.Join(c.args, " "), "--roost") && c.environ == nil {
					args = append(args, "--roost", dir)
				}
				if code, _, _ := run(args, c.environ...); code != c.want {
					t.Errorf("exited %d, want %d", code, c.want)
				}
			})
		}
		t.Run("a capture that carries the marker is refused as a policy", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			if err := os.WriteFile(filepath.Join(dir, "captures/sanitized/cap/UNSANITIZED"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"})
			if code != int(exit.Policy) || stdout != "" || !strings.Contains(stderr, "UNSANITIZED") {
				t.Errorf("exited %d, printing %q and saying %q", code, stdout, stderr)
			}
			if _, err := os.Stat(filepath.Join(dir, "platforms/scaf")); err == nil {
				t.Error("a refused scaffold left its tree")
			}
		})
		t.Run("a capture whose report is missing is refused as a policy", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			if err := os.Remove(filepath.Join(dir, "captures/sanitized/cap.sanitize-report.json")); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"})
			want := "tyto roost scaffold: the capture's sanitize report is missing or does not verify\n"
			if code != int(exit.Policy) || stderr != want {
				t.Errorf("exited %d, saying %q, want %q", code, stderr, want)
			}
		})
	})

	t.Run("T-ROOST-027", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		deny := filepath.Join(t.TempDir(), "deny")
		if err := os.WriteFile(deny, []byte("RootService\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			args []string
			want int
		}{
			{"scaffold with a denylist the capture is not clean by",
				[]string{"scaffold", "--platform", "scaf", "--denylist", deny}, int(exit.Policy)},
			{"gaps with a denylist the capture is not clean by", []string{"gaps", "--denylist", deny}, int(exit.Policy)},
			{"gaps with a waivers file that is not there", []string{"gaps", "--waivers", deny + ".absent"}, int(exit.Usage)},
		} {
			t.Run(c.name, func(t *testing.T) {
				args := append([]string{"roost"}, c.args...)
				if code, stdout, _ := run(append(args, "--roost", dir, "--capture", "cap")); code != c.want || stdout != "" {
					t.Errorf("exited %d printing %q, want %d and nothing", code, stdout, c.want)
				}
			})
		}
	})

	t.Run("T-ROOST-011", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		scaffold := []string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"}
		if code, _, stderr := run(scaffold); code != 0 {
			t.Fatalf("scaffold exited %d: %s", code, stderr)
		}
		t.Run("gaps are exit 1, listed one a line", func(t *testing.T) {
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", dir, "--capture", "cap"})
			counter := strings.Contains(stdout, "cap\tquantity\t") && strings.Contains(stdout, "RXBytes\n")
			if code != int(exit.Findings) || !counter {
				t.Errorf("exited %d, printing %q, want the counter's gap and exit 1", code, stdout)
			}
		})
		t.Run("--json is one object of the captures and their gaps", func(t *testing.T) {
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", dir, "--json"})
			var got struct {
				Captures []struct {
					Capture string
					Gaps    []struct {
						Class, File, Pointer string
						Count                int
					}
				}
			}
			if err := json.Unmarshal([]byte(stdout), &got); err != nil || code != int(exit.Findings) || len(got.Captures) != 1 ||
				got.Captures[0].Capture != "cap" || len(got.Captures[0].Gaps) == 0 {
				t.Errorf("exited %d printing %q: %v", code, stdout, err)
			}
		})
		t.Run("a roost with no captures says so, in text and in --json, and exits 0", func(t *testing.T) {
			empty := authortest.Empty(t)
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", empty})
			if code != 0 || stdout != "the roost holds no captures to compare\n" {
				t.Errorf("exited %d, printing %q", code, stdout)
			}
			code, stdout, _ = run([]string{"roost", "gaps", "--roost", empty, "--json"})
			if code != 0 || strings.TrimSpace(stdout) != `{"captures":[],"empty":"the roost holds no captures to compare"}` {
				t.Errorf("exited %d, printing %q", code, stdout)
			}
		})
		t.Run("a capture with no gaps prints no such line and exits 0", func(t *testing.T) {
			covered := authortest.Roost(t, "plain", "cap")
			scaffold := []string{"roost", "scaffold", "--roost", covered, "--capture", "cap", "--platform", "scaf"}
			if code, _, stderr := run(scaffold); code != 0 {
				t.Fatalf("scaffold exited %d: %s", code, stderr)
			}
			if err := os.WriteFile(filepath.Join(covered, "families/plain.yaml"), []byte(coveredFamily), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", covered})
			if code != 0 || stdout != "" {
				t.Errorf("exited %d, printing %q, want 0 and nothing", code, stdout)
			}
			code, stdout, _ = run([]string{"roost", "gaps", "--roost", covered, "--json"})
			if code != 0 || strings.TrimSpace(stdout) != `{"captures":[{"capture":"cap","gaps":[]}]}` {
				t.Errorf("exited %d, printing %q, want the capture with no gaps and no other member", code, stdout)
			}
		})
		t.Run("a capture the roost does not hold is a usage error", func(t *testing.T) {
			if code, _, _ := run([]string{"roost", "gaps", "--roost", dir, "--capture", "absent"}); code != int(exit.Usage) {
				t.Errorf("exited %d, want %d", code, exit.Usage)
			}
		})
	})
}

// coveredFamily is the plain family with the forms the plain machine's capture shows stated.
func TestRoostGapsPropose(t *testing.T) {
	t.Run("T-ROOST-060", func(t *testing.T) {
		covered := authortest.Roost(t, "plain", "cap")
		if err := os.WriteFile(filepath.Join(covered, "families/plain.yaml"), []byte(coveredFamily), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run("a capture whose one gap nothing can be proposed for is judged, and exits 1", func(t *testing.T) {
			if code, _, _ := run([]string{"roost", "gaps", "--roost", covered}); code != int(exit.Findings) {
				t.Fatalf("gaps exited %d, want the capture untagged, so the test shows something", code)
			}
			want := "---\n# proposed: cap untagged 1\n# file: -\n# at: /captures\n# judgement: no set that lists captures " +
				"fits the capture's family and image: scaffold a tree from it, or list it in a set by hand\n"
			code, stdout, stderr := run([]string{"roost", "gaps", "--roost", covered, "--propose"})
			if code != int(exit.Findings) || stdout != want || stderr != "tyto roost gaps: 1 proposals\n" {
				t.Errorf("exited %d, printing %q and saying %q, want 1 and %q", code, stdout, stderr, want)
			}
		})
		t.Run("proposals are exit 1, each a document headed by what it closes", func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			code, _, stderr := run([]string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"})
			if code != 0 {
				t.Fatalf("scaffold exited %d: %s", code, stderr)
			}
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", dir, "--capture", "cap", "--propose"})
			if code != int(exit.Findings) || !strings.HasPrefix(stdout, "---\n# proposed: cap ") ||
				!strings.Contains(stdout, "\n# proposed: cap quantity 1\n") {
				t.Errorf("exited %d, printing %q, want the counters' proposals and exit 1", code, stdout)
			}
		})
		t.Run("--propose with --json is a usage error", func(t *testing.T) {
			code, stdout, _ := run([]string{"roost", "gaps", "--roost", covered, "--propose", "--json"})
			if code != int(exit.Usage) || stdout != "" {
				t.Errorf("exited %d, printing %q, want %d and nothing", code, stdout, exit.Usage)
			}
		})
	})
}

const coveredFamily = `apiVersion: tyto/v1
kind: Family
baseline: dmtf
fingerprint:
  controllers:
    bmc: {etag: 16}
roles:
  system: /redfish/v1/Systems/1
  manager: /redfish/v1/Managers/1
defaults:
  bodies:
    etag: {value: {digits: 16}, from: manual}
  errors:
    envelope: {value: direct, from: manual}
    code: {value: Base.1.6.2., from: manual}
    messageId: {value: Base.1.6.2., from: manual}
  writes:
    precondition: {value: {status: 412, form: redfish, messageId: PreconditionFailed}, from: manual}
`

func TestRoostGapsWaivers(t *testing.T) {
	t.Run("T-ROOST-064", func(t *testing.T) {
		dir := authortest.Roost(t, "plain", "cap")
		given := filepath.Join(t.TempDir(), "given.jsonl")
		if err := os.WriteFile(given, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Run("waivers given for every capture at once are a usage error", func(t *testing.T) {
			code, stdout, stderr := run([]string{"roost", "gaps", "--roost", dir, "--waivers", given})
			if code != int(exit.Usage) || stdout != "" || !strings.Contains(stderr, "--waivers") {
				t.Errorf("exited %d, printing %q and saying %q, want a usage error naming --waivers", code, stdout, stderr)
			}
		})
	})
}

// webServed are the changes that give the plain machine the Redfish service's own documents, tagged as its web server tags
// files, and its chassis' style the one given.
func webServed(chassis string) []machines.Change {
	const plain = "machines/plain.yaml"
	return []machines.Change{
		machines.Replace(plain, "errors:\n  error:\n", `  web:
    etag: {digits: 12, quoted: false}
    contentType: application/json
    headers: [[Content-Type, "${type}"], [Content-Length, "${length}"], [ETag, "${etag}"], [Date, "${date}"]]
errors:
  error:
`),
		machines.Replace(plain, "  - path: /redfish/v1/Systems\n", `  - path: /redfish/v1/odata
    style: web
    allow: GET
    body: {"@odata.context": /redfish/v1/$metadata, value: []}
  - path: /redfish/v1/Registries
    style: web
    allow: GET
    collection: {type: MessageRegistryFileCollection, name: Registries, members: [/redfish/v1/Registries/Base]}
  - path: /redfish/v1/Registries/Base
    style: web
    allow: GET
    body: {"@odata.type": "#MessageRegistryFile.v1_1_0.MessageRegistryFile", Id: Base, Name: Base,
      Links: {"@odata.id": "/redfish/v1/Registries/Base?$select=Name"}}
  - path: /redfish/v1/Systems
`),
		machines.Replace(plain, "  - path: /redfish/v1/Chassis/1\n    style: bmc\n",
			"  - path: /redfish/v1/Chassis/1\n    style: "+chassis+"\n"),
	}
}

// Answers no mark names at the service's own documents are counted as known, a query's as any, and are no gap; any other is
// one.
func TestRoostGapsKnown(t *testing.T) {
	t.Run("T-ROOST-145", func(t *testing.T) {
		const line = "cap\tknown\t-\t4\t/fingerprint/controllers\n"
		for _, c := range []struct {
			chassis, text, json, said, shapes string
			code                              exit.Kind
		}{
			{"bmc", line, `{"captures":[{"capture":"cap","gaps":[],"known":4}]}`, "", "", exit.OK},
			{"web", "cap\tfingerprint\tfamilies/plain.yaml\t1\t/fingerprint/controllers\n" + line,
				`{"captures":[{"capture":"cap","gaps":[{"class":"fingerprint","file":"families/plain.yaml",` +
					`"pointer":"/fingerprint/controllers","count":1}],"known":4}]}`,
				"tyto roost gaps: 1 gaps\n", "by the shape of their ETag: 1 hex of 12 digits with no quotes\n", exit.Findings},
		} {
			t.Run("a chassis of the style "+c.chassis, func(t *testing.T) {
				dir := authortest.Empty(t)
				authortest.CaptureOf(t, dir, machines.Crafted(t, webServed(c.chassis)...), "plain", "cap")
				scaffold := []string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf"}
				if code, _, stderr := run(scaffold); code != 0 {
					t.Fatalf("scaffold exited %d: %s", code, stderr)
				}
				if err := os.WriteFile(filepath.Join(dir, "families/plain.yaml"), []byte(coveredFamily), 0o600); err != nil {
					t.Fatal(err)
				}
				gaps := []string{"roost", "gaps", "--roost", dir}
				if code, stdout, stderr := run(gaps); code != int(c.code) || stdout != c.text || stderr != c.said {
					t.Errorf("exited %d, printing %q and saying %q, want %d, %q and %q", code, stdout, stderr, c.code, c.text,
						c.said)
				}
				if code, stdout, _ := run(append(gaps, "--json")); code != int(c.code) || strings.TrimSpace(stdout) != c.json {
					t.Errorf("--json exited %d, printing %q, want %d and %q", code, stdout, c.code, c.json)
				}
				code, stdout, _ := run(append(gaps, "--propose"))
				if code != int(c.code) || (stdout == "") != (c.shapes == "") || !strings.HasSuffix(stdout, c.shapes) {
					t.Errorf("--propose exited %d, printing %q, want %d and the open answers alone", code, stdout, c.code)
				}
			})
		}
	})
}
