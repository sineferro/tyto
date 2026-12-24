// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/ingest/importer"
)

// causes are the refusals that tell one way out of the format from another.
var causes = []error{importer.ErrNoInput, importer.ErrNotDir, importer.ErrName, importer.ErrPath, importer.ErrTree,
	importer.ErrNoFile, importer.ErrFile, importer.ErrLine, importer.ErrBodyFile, importer.ErrProbeSeq,
	importer.ErrProbeLine, importer.ErrHeader, importer.ErrStrict, importer.ErrRoot}

// nextLine is the number the line appended to name under dir takes.
func nextLine(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(bytes.Count(data, []byte{'\n'}) + 1)
}

// soundDir is a sanitized capture directory of a root and one resource holding c.
func soundDir(t *testing.T, c string) string {
	t.Helper()
	ds := crawlSpec("", markedFamily, native(root, serviceRoot), native(root+"/Systems", `{"Name": "`+c+`"}`))
	ds.name = "capture-" + c
	return captureDir(t, ds)
}

func importErr(path string) error {
	_, _, err := importer.Import(path, withTable(importer.Options{}))
	return err
}

func recordsErr(recs ...rec) error {
	_, _, err := importer.ImportRecords(recordsFrom(recs), byMarked())
	return err
}

// dirCause is a cause put into a sound directory: corrupt breaks it and returns where the refusal points.
func dirCause(corrupt func(t *testing.T, dir, c string) string) func(*testing.T, string, bool) (string, error) {
	return func(t *testing.T, c string, broken bool) (string, error) {
		dir := soundDir(t, c)
		at := ""
		if broken {
			at = corrupt(t, dir, c)
		}
		return at, importErr(dir)
	}
}

// Each way out of the format is refused as malformed by a cause of its own, which names its rule and the place, a file
// and line of the directory, a request by its seq or a record by its index, and no other cause; the same fault in
// other bytes reads alike, and the input without the fault imports.
func TestRefusalCauses(t *testing.T) {
	t.Run("T-REPLAY-223", func(t *testing.T) {
		for _, c := range []struct {
			name string
			// in imports the input, broken by the cause or not, and returns the place the refusal must name and the refusal.
			in   func(t *testing.T, c string, broken bool) (string, error)
			want error
		}{
			{"a path that is not there", func(t *testing.T, c string, broken bool) (string, error) {
				if broken {
					return "", importErr(filepath.Join(t.TempDir(), "absent-"+c))
				}
				return "", importErr(soundDir(t, c))
			}, importer.ErrNoInput},
			{"a file", func(t *testing.T, c string, broken bool) (string, error) {
				dir := soundDir(t, c)
				if broken {
					return "", importErr(filepath.Join(dir, "capture.json"))
				}
				return "", importErr(dir)
			}, importer.ErrNotDir},
			{"a capture name of two components", func(t *testing.T, c string, broken bool) (string, error) {
				dir, _ := heldRoost(t)
				name := "cap"
				if broken {
					name = "../sanitized/cap"
				}
				_, _, err := importedRoot(t, openRoost(t, dir), name)
				return "", err
			}, importer.ErrName},
			{"a capture that is a link", func(t *testing.T, c string, broken bool) (string, error) {
				dir, capDir := heldRoost(t)
				name := "cap"
				if broken {
					name = "link-" + c
					symlink(t, capDir, filepath.Join(dir, "captures", "sanitized", name))
				}
				_, _, err := importedRoot(t, openRoost(t, dir), name)
				return "", err
			}, importer.ErrPath},
			{"a directory that cannot be read", func(t *testing.T, c string, broken bool) (string, error) {
				if os.Geteuid() == 0 {
					t.Skip("root reads a directory whatever its mode")
				}
				dir := soundDir(t, c)
				if broken {
					sealed := filepath.Join(dir, "bodies")
					if err := os.Chmod(sealed, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { os.Chmod(sealed, 0o700) })
				}
				return "", importErr(dir)
			}, importer.ErrTree},
			{"no capture.json", dirCause(func(t *testing.T, dir, _ string) string {
				rewrite(t, dir, "capture.json", nil)
				return "capture.json"
			}), importer.ErrNoFile},
			{"no volatile.json", dirCause(func(t *testing.T, dir, _ string) string {
				rewrite(t, dir, "volatile.json", nil)
				return "volatile.json"
			}), importer.ErrNoFile},
			{"an unknown key in capture.json", dirCause(func(t *testing.T, dir, c string) string {
				data, err := os.ReadFile(filepath.Join(dir, "capture.json"))
				if err != nil {
					t.Fatal(err)
				}
				rewrite(t, dir, "capture.json", bytes.Replace(data, []byte("{"), []byte(`{"`+c+`":1,`), 1))
				return "capture.json"
			}), importer.ErrFile},
			{"volatile.json not one value", dirCause(func(t *testing.T, dir, c string) string {
				rewrite(t, dir, "volatile.json", []byte(`{"complete":false,"resources":[]} "`+c+`"`))
				return "volatile.json"
			}), importer.ErrFile},
			{"a null in requests.jsonl", dirCause(func(t *testing.T, dir, c string) string {
				n := nextLine(t, dir, "requests.jsonl")
				appendTo(t, dir, "requests.jsonl", `{"`+c+`": null}`+"\n")
				return "requests.jsonl line " + n
			}), importer.ErrLine},
			{"a probe outcome out of its values", dirCause(func(t *testing.T, dir, c string) string {
				n := nextLine(t, dir, "probes.jsonl")
				appendTo(t, dir, "probes.jsonl", `{"id":"x","target":"/redfish/v1","outcome":"`+c+`"}`+"\n")
				return "probes.jsonl line " + n
			}), importer.ErrLine},
			{"a link action out of its values", dirCause(func(t *testing.T, dir, c string) string {
				n := nextLine(t, dir, "links.jsonl")
				appendTo(t, dir, "links.jsonl",
					`{"from":"/redfish/v1","pointer":"/a","raw":"/b","key":"/b","action":"`+c+`"}`+"\n")
				return "links.jsonl line " + n
			}), importer.ErrLine},
			{"a body that differs from its record", dirCause(func(t *testing.T, dir, c string) string {
				rewrite(t, dir, "bodies/2.json", []byte(`{"Name":"`+c+`" }`))
				return "request seq 2"
			}), importer.ErrBodyFile},
			{"a body file missing", dirCause(func(t *testing.T, dir, _ string) string {
				rewrite(t, dir, "bodies/2.json", nil)
				return "request seq 2"
			}), importer.ErrBodyFile},
			{"a probe on a seq no line has", func(t *testing.T, _ string, broken bool) (string, error) {
				dir := captureDir(t, probeSpec())
				if !broken {
					return "", importErr(dir)
				}
				probes := slices.Clone(probeSpec().probes)
				probes[1].Seq = new(99)
				rewriteProbes(t, dir, probes)
				return "probes.jsonl line 2", importErr(dir)
			}, importer.ErrProbeSeq},
			{"a probe on another target's line", func(t *testing.T, _ string, broken bool) (string, error) {
				dir := captureDir(t, probeSpec())
				if !broken {
					return "", importErr(dir)
				}
				probes := slices.Clone(probeSpec().probes)
				probes[2].Target = root + "/Systems"
				rewriteProbes(t, dir, probes)
				return "probes.jsonl line 3", importErr(dir)
			}, importer.ErrProbeLine},
			{"a header no writer writes", func(t *testing.T, c string, broken bool) (string, error) {
				r := native(root+"/Systems", `{"Name": "`+c+`"}`)
				h := answerer.Header{Name: "X-Note", Value: "a"}
				if broken {
					h.Name = "X(" + c + ")"
				}
				r.headers = append(r.headers, h)
				return "record index 1", recordsErr(native(root, serviceRoot), r)
			}, importer.ErrHeader},
			{"a name given twice", func(t *testing.T, c string, broken bool) (string, error) {
				body := `{"Name": "` + c + `", "Id": "1"}`
				if broken {
					body = `{"Name": "` + c + `", "Name": "1"}`
				}
				return "the fault duplicate-name, at record index 1",
					recordsErr(native(root, serviceRoot), native(root+"/Systems", body))
			}, importer.ErrStrict},
			{"a service root that is no JSON, with a path in both slash forms", func(t *testing.T, c string,
				broken bool) (string, error) {
				body := serviceRoot
				if broken {
					body = "<html>" + c + "</html>"
				}
				return "record index 0",
					recordsErr(native(root, body), native(root+"/Systems", `{}`), native(root+"/Systems/", `{}`))
			}, importer.ErrRoot},
		} {
			t.Run(c.name, func(t *testing.T) {
				if _, err := c.in(t, canary, false); err != nil {
					t.Fatalf("the input without the fault was refused: %v", err)
				}
				var msgs []string
				for _, canary := range []string{canary, otherCanary} {
					at, err := c.in(t, canary, true)
					switch {
					case !errors.Is(err, c.want) || !errors.Is(err, importer.ErrMalformed):
						t.Fatalf("refused with %v, want %v", err, c.want)
					case !strings.Contains(err.Error(), c.want.Error()) || !strings.Contains(err.Error(), at):
						t.Errorf("the refusal %q does not name its rule and %q", err, at)
					case strings.Contains(err.Error(), canary):
						t.Errorf("the refusal quotes the input: %q", err)
					}
					for _, other := range causes {
						if other != c.want && errors.Is(err, other) {
							t.Errorf("the refusal %q is also %q", err, other)
						}
					}
					msgs = append(msgs, err.Error())
				}
				if msgs[0] != msgs[1] {
					t.Errorf("the same fault in other bytes gave %q and %q", msgs[0], msgs[1])
				}
			})
		}
	})
}
