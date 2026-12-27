// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/tls"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/characterize"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/authortest"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/internal/command"
)

// proposals is what Propose prints for the capture cap of the roost at dir.
func proposals(t *testing.T, dir string) string {
	t.Helper()
	all, err := propose(characterize.Request{Roost: dir, Capture: "cap"})
	if err != nil {
		t.Fatalf("Propose = %v", err)
	}
	return all[0].Text()
}

// scaffoldProbed is probed with the capture scaffolded as platform tree scaf.
func scaffoldProbed(t *testing.T, machine string, changes ...machines.Change) string {
	t.Helper()
	dir := probed(t, machine, changes...)
	if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
	return dir
}

// settled puts the text value at pointer of file in the roost at dir, as the characteriser does where a proposal leaves
// a value blank for a judgement.
func settled(t *testing.T, dir, file, pointer, value string) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(readFile(t, dir, file), &doc); err != nil || len(doc.Content) == 0 {
		t.Fatalf("%s does not read: %v", file, err)
	}
	authortest.Put(t, doc.Content[0], pointer, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}, true)
	out, err := authortest.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, file, string(out))
}

// closes applies the proposals of the roost at dir and holds that roost check takes the roost and that gaps lists none of
// the classes then.
func closes(t *testing.T, dir string, classes ...string) {
	t.Helper()
	applied(t, dir, proposals(t, dir))
	if code, said := check(t, dir); code != 0 {
		t.Fatalf("roost check exited %d on the roost with the proposals in: %s", code, said)
	}
	if got := gapsOf(t, dir, classes...); len(got) != 0 {
		t.Errorf("gaps %v left with the proposals in", got)
	}
}

// restated replaces old with new in the plain family of the roost at dir, and is dir.
func restated(t *testing.T, dir, old, new string) string {
	t.Helper()
	fam := string(readFile(t, dir, "families/plain.yaml"))
	if !strings.Contains(fam, old) {
		t.Fatalf("the plain family does not hold %q", old)
	}
	writeFile(t, dir, "families/plain.yaml", strings.Replace(fam, old, new, 1))
	return dir
}

// putYAML puts the YAML text at pointer of file in the roost at dir, in place of what is there.
func putYAML(t *testing.T, dir, file, pointer, text string) {
	t.Helper()
	var doc, v yaml.Node
	if err := yaml.Unmarshal(readFile(t, dir, file), &doc); err != nil || len(doc.Content) == 0 {
		t.Fatalf("%s does not read: %v", file, err)
	}
	if err := yaml.Unmarshal([]byte(text), &v); err != nil || len(v.Content) == 0 {
		t.Fatalf("%q is no YAML: %v", text, err)
	}
	authortest.Put(t, doc.Content[0], pointer, v.Content[0], true)
	out, err := authortest.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, file, string(out))
}

// erring are the changes that give the levels machine a failure in the Redfish form, its code and message id under the
// prefixes given.
func erring(code, id string) []machines.Change {
	return []machines.Change{
		machines.Replace("machines/levels.yaml", "errors:\n", "errors:\n  error:\n    contentType: application/json\n"+
			"    headers: [[Content-Type, \"${type}\"], [Content-Length, \"${length}\"], [Date, \"${date}\"]]\n"),
		machines.Replace("machines/levels.yaml", "answers:\n", "errorCodes: {code: "+code+", messageId: "+id+
			", message: The request failed.}\nfailures:\n  - {path: /redfish/v1/Systems/Self/LogServices, status: 500, "+
			"form: error, error: {code: GeneralError, messageId: InternalError}}\nanswers:\n"),
		machines.Replace("machines/levels.yaml", "      PowerState: \"On\"\n",
			"      PowerState: \"On\"\n      LogServices: {\"@odata.id\": /redfish/v1/Systems/Self/LogServices}\n"),
	}
}

// stating is the roost at dir with these lines in the plain family's defaults.
func stating(t *testing.T, dir, lines string) string {
	return restated(t, dir, "defaults:\n", "defaults:\n"+lines)
}

// inventoried is the plain machine with a BMC and a BIOS inventory member whose bodies are bmc and bios, and the
// models a key reads.
func inventoried(bmc, bios string) []machines.Change { return inventoriedAs("BMC", bmc, bios) }

// inventoriedAs is inventoried with the BMC's member of the id given.
func inventoriedAs(id, bmc, bios string) []machines.Change {
	return []machines.Change{machines.Replace("machines/plain.yaml",
		"  - path: /redfish/v1/SessionService\n", `  - path: /redfish/v1/UpdateService/FirmwareInventory/`+id+`
    style: bmc
    allow: GET
    build: SoftwareInventory
    version: v1_15_0
    body: `+bmc+`
  - path: /redfish/v1/UpdateService/FirmwareInventory/BIOS
    style: bmc
    allow: GET
    build: SoftwareInventory
    version: v1_15_0
    body: `+bios+`
  - path: /redfish/v1/SessionService
`), machines.Replace("machines/plain.yaml", "SessionService: {\"@odata.id\": /redfish/v1/SessionService}",
		"SessionService: {\"@odata.id\": /redfish/v1/SessionService}\n      UpdateService: {\"@odata.id\": "+
			"/redfish/v1/UpdateService/FirmwareInventory/"+id+"}"),
		machines.Replace("machines/plain.yaml", "body: {Name: Chassis,", "body: {Name: Chassis, Model: C1,"),
		machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: S1\n")}
}

const related = `RelatedItem: [{"@odata.id": /redfish/v1/Managers/1}]`

// paged is the change that gives the plain machine's systems in pages of one.
var paged = machines.Replace("machines/plain.yaml", `  - path: /redfish/v1/Systems
    style: bmc
    allow: GET
    collection: {type: ComputerSystemCollection, name: Systems, members: [/redfish/v1/Systems/1]}`,
	`  - path: /redfish/v1/Systems
    style: bmc
    allow: GET
    body: {"@odata.type": "#ComputerSystemCollection.ComputerSystemCollection", Name: Systems, "Members@odata.count": 2,
      Members: [{"@odata.id": /redfish/v1/Systems/1}], "Members@odata.nextLink": "/redfish/v1/Systems?$skip=1"}`)

// managed is the change that gives the plain machine's manager the firmware version given.
func managed(version string) machines.Change {
	return machines.Replace("machines/plain.yaml", `FirmwareVersion: "1.0"`, `FirmwareVersion: "`+version+`"`)
}

// unfilled is the change, after paged, that gives its page no members, and stepping the one that gives its next link the
// query given.
var unfilled = machines.Replace("machines/plain.yaml",
	`Members: [{"@odata.id": /redfish/v1/Systems/1}], "Members@odata.nextLink"`,
	`Members: [], "Members@odata.nextLink"`)

func stepping(query string) machines.Change {
	return machines.Replace("machines/plain.yaml", `"/redfish/v1/Systems?$skip=1"`, `"/redfish/v1/Systems?`+query+`"`)
}

func TestPropose(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-047", func(t *testing.T) {
		t.Run("a not-found form the capture shows is proposed as the form, and its head where it is not the controller's own",
			func(t *testing.T) {
				dir := probed(t, "plain")
				fs := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/defaults/errors/notFound" })
				if i < 0 {
					t.Fatalf("no not-found form proposed in %+v", fs)
				}
				f := fs[i]
				if f.File != "families/plain.yaml" || f.YAML != "value: empty\nfrom: capture\n" || len(f.Needs) != 0 ||
					len(f.Judgements) != 0 {
					t.Errorf("proposal %+v, want the empty form from the capture at the family's not-found form", f)
				}
				h := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/defaults/errors/heads/empty" })
				if h < 0 || fs[h].YAML != "value:\n  - [Content-Length, \"0\"]\n  - [Date, \"\"]\nfrom: capture\n" ||
					len(fs[h].Needs) != 0 || len(fs[h].Judgements) != 1 {
					t.Errorf("proposals %+v, want the probe's head, in its order, its date left to write", fs)
				}
			})
		t.Run("a not-found head as the controller's own is proposed none", func(t *testing.T) {
			dir := probed(t, "plain", machines.Replace("machines/plain.yaml",
				`    headers: [[Content-Length, "${length}"], [Date, "${date}"]]`,
				`    headers: [[Content-Length, "${length}"], [OData-Version, "4.0"], [Date, "${date}"]]`))
			fs := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
			if !slices.ContainsFunc(fs, func(f fragment) bool { return f.At == "/defaults/errors/notFound" }) ||
				slices.ContainsFunc(fs, func(f fragment) bool { return strings.Contains(f.At, "/heads/") }) {
				t.Errorf("proposals %+v, want the form and no head", fs)
			}
		})
		t.Run("not-found answers of several forms are judged, and wait on forms by prefix", func(t *testing.T) {
			dir := probed(t, "relay")
			f := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)[0]
			if f.At != "/defaults/errors/notFound" || len(f.Judgements) != 1 ||
				!slices.Equal(f.Needs, []string{"not-found-by-prefix"}) {
				t.Errorf("proposal %+v, want a judgement of the other forms and the capabilities they wait on", f)
			}
		})
		t.Run("the unauthorised answer is proposed whole, each text that is no form blank", func(t *testing.T) {
			dir := probed(t, "plain")
			got := yamlOf(fragments(t, proposals(t, dir)), characterize.AnswerForm, "/defaults/sessions/unauthorized")
			for _, want := range []string{"  status: 401\n", "    - [Content-Type, application/json]\n",
				"    - [OData-Version, \"4.0\"]\n", `\"code\":\"Base.1.4.0.GeneralError\",\"message\":\"\"`,
				`\"MessageId\":\"Base.1.4.ResourceAtUriUnauthorized\",\"Severity\":\"Critical\"`, "from: capture\n"} {
				if !strings.Contains(got, want) {
					t.Errorf("the unauthorised answer proposed:\n%s\ndoes not hold %q", got, want)
				}
			}
			var v struct {
				Value struct {
					Headers [][]string
					Body    string
				}
			}
			if err := yaml.Unmarshal([]byte(got), &v); err != nil {
				t.Fatal(err)
			}
			length := slices.IndexFunc(v.Value.Headers, func(h []string) bool { return h[0] == "Content-Length" })
			if length < 0 || v.Value.Headers[length][1] != strconv.Itoa(len(v.Value.Body)) {
				t.Errorf("headers %v, want a length that is the proposed body's, %d", v.Value.Headers, len(v.Value.Body))
			}
		})
		t.Run("a challenge keeps its scheme alone, and says so", func(t *testing.T) {
			dir := probed(t, machines.RackmountName)
			got := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
			i := slices.IndexFunc(got, func(f fragment) bool { return f.At == "/defaults/sessions/unauthorized" })
			if i < 0 || !strings.Contains(got[i].YAML, "    - [WWW-Authenticate, Basic]\n") ||
				!slices.ContainsFunc(got[i].Judgements, func(j string) bool {
					return strings.HasSuffix(j, ": WWW-Authenticate")
				}) {
				t.Errorf("proposals %+v, want the challenge's scheme, judged as cut", got)
			}
		})
		t.Run("a family that states the forms is proposed nothing of them", func(t *testing.T) {
			dir := stating(t, probed(t, "plain"), `  errors:
    notFound: {value: empty, from: manual}
  sessions:
    unauthorized: {value: {status: 401, headers: [[Content-Type, x], [Content-Length, "0"], [OData-Version, "4.0"], `+
				`[Date, x]]}, from: manual}
`)
			if got := of(fragments(t, proposals(t, dir)), characterize.AnswerForm); len(got) != 0 {
				t.Errorf("proposals %+v, want none of a stated form", got)
			}
		})
		t.Run("the answer forms proposed close their gaps", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain"), characterize.AnswerForm)
		})
	})

	t.Run("T-ROOST-048", func(t *testing.T) {
		reversed := func(t *testing.T, dir string) string {
			return stating(t, dir, `  sessions:
    unauthorized:
      value:
        status: 401
        headers: [[Date, "Thu, 01 Jan 1970 00:00:00 GMT"], [OData-Version, "4.1"], [Content-Length, "0"], `+
				`[Content-Type, application/json]]
      from: manual
`)
		}
		t.Run("headers stated in another order are proposed in the captured order, each keeping its stated value",
			func(t *testing.T) {
				dir := reversed(t, probed(t, "plain"))
				got := of(fragments(t, proposals(t, dir)), characterize.HeaderOrder)
				want := "- [Content-Type, application/json]\n- [Content-Length, \"0\"]\n- [OData-Version, \"4.1\"]\n" +
					"- [Date, \"Thu, 01 Jan 1970 00:00:00 GMT\"]\n"
				if len(got) != 1 || got[0].Mode != "replaces" || got[0].At != "/defaults/sessions/unauthorized/value/headers" ||
					got[0].YAML != want || len(got[0].Judgements) != 1 {
					t.Errorf("proposals %+v, want the stated headers replaced in the captured order:\n%s", got, want)
				}
			})
		t.Run("headers stated in the captured order are proposed nothing", func(t *testing.T) {
			dir := stating(t, probed(t, "plain"), `  sessions:
    unauthorized: {value: {status: 401, headers: [[Content-Type, x], [Content-Length, "0"], [OData-Version, "4.0"], `+
				`[Date, x]]}, from: manual}
`)
			if got := of(fragments(t, proposals(t, dir)), characterize.HeaderOrder); len(got) != 0 {
				t.Errorf("proposals %+v, want none", got)
			}
		})
		t.Run("the order proposed closes the gap", func(t *testing.T) {
			closes(t, reversed(t, scaffoldProbed(t, "plain")), characterize.HeaderOrder)
		})
		t.Run("headers the family's entry for the image states are proposed there", func(t *testing.T) {
			dir := probed(t, "levels", machines.Replace("machines/levels.yaml", "answers:\n",
				"answers:\n  unauthorized: {status: 401, form: empty}\n"))
			const l2 = "  - line: ALPHA\n    channel: STD\n    version: L2"
			fam := string(readFile(t, dir, "families/levels.yaml"))
			if strings.Count(fam, l2) != 1 {
				t.Fatal("the levels family has no one entry for L2 to put the headers before")
			}
			writeFile(t, dir, "families/levels.yaml", strings.Replace(fam, l2, "      sessions:\n        unauthorized: "+
				"{value: {status: 401, headers: [[Date, x], [Content-Length, \"0\"]]}, from: manual}\n"+l2, 1))
			got := of(fragments(t, proposals(t, dir)), characterize.HeaderOrder)
			if len(got) != 1 || got[0].At != "/images/0/profile/sessions/unauthorized/value/headers" {
				t.Errorf("proposals %+v, want the order proposed in the image's entry", got)
			}
		})
	})

	t.Run("T-ROOST-049", func(t *testing.T) {
		styled := func(etag string) machines.Change {
			return machines.Replace("machines/plain.yaml", "etag: {digits: 16, quoted: true}", "etag: "+etag)
		}
		for _, c := range []struct {
			name, etag, want string
			judged           bool
			needs            []string
		}{
			{"a hash of the body", "{digits: 16, quoted: true}", "value:\n  digits: 16\nfrom: capture\n", false, nil},
			{"upper case, of the path and the body", "{digits: 12, upper: true, quoted: true, withPath: true}",
				"value:\n  digits: 12\n  upper: true\nfrom: capture\n", false, []string{"etag-with-path"}},
			{"drawn from the seed", "{digits: 16, quoted: true, seeded: true}",
				"value:\n  digits: 16\n  seeded: true\nfrom: capture\n", true, nil},
			{"weak", "{digits: 16, quoted: true, weak: true}", "value:\n  digits: 16\nfrom: capture\n", false,
				[]string{"etag-weak"}},
			{"unquoted", "{digits: 16}", "value:\n  digits: 16\nfrom: capture\n", false, []string{"etag-unquoted"}},
		} {
			t.Run("tags "+c.name, func(t *testing.T) {
				dir := probed(t, "plain", styled(c.etag))
				got := of(fragments(t, proposals(t, dir)), characterize.ETagForm)
				drawn := func(j string) bool { return strings.HasSuffix(j, "drawn from the controller's seed") }
				if len(got) != 1 || got[0].At != "/defaults/bodies/etag" || got[0].YAML != c.want ||
					!slices.Equal(got[0].Needs, c.needs) || slices.ContainsFunc(got[0].Judgements, drawn) != c.judged {
					t.Errorf("proposals %+v, want %q needing %v, judged %v", got, c.want, c.needs, c.judged)
				}
			})
		}
		t.Run("a family that states the form is proposed none", func(t *testing.T) {
			dir := stating(t, probed(t, "plain"), "  bodies:\n    etag: {value: {digits: 16}, from: manual}\n")
			if got := of(fragments(t, proposals(t, dir)), characterize.ETagForm); len(got) != 0 {
				t.Errorf("proposals %+v, want none", got)
			}
		})
		t.Run("the form proposed closes the gap", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain", styled("{digits: 12, upper: true, quoted: true}")), characterize.ETagForm)
		})
		t.Run("a drawn form, and the answers' heads, applied as printed, load and close their gaps", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain", styled("{digits: 16, quoted: true, seeded: true}")), characterize.ETagForm,
				characterize.AnswerForm)
		})
	})

	t.Run("T-ROOST-050", func(t *testing.T) {
		t.Run("the envelope, the code and the message id are proposed as the prefixes the errors follow", func(t *testing.T) {
			fs := fragments(t, proposals(t, probed(t, "plain")))
			for at, want := range map[string]string{"/defaults/errors/envelope": "value: wrapped\nfrom: capture\n",
				"/defaults/errors/code":      "value: Base.1.4.0.\nfrom: capture\n",
				"/defaults/errors/messageId": "value: Base.1.4.\nfrom: capture\n"} {
				if got := yamlOf(fs, characterize.ErrorForm, at); got != want {
					t.Errorf("at %s proposed %q, want %q", at, got, want)
				}
			}
		})
		t.Run("errors of no one envelope are judged and wait on a capability", func(t *testing.T) {
			direct := machines.Replace("machines/plain.yaml", "failures:\n",
				"failures:\n  - {path: /redfish/v1/Managers/1/LogServices, status: 500, form: error, "+
					"error: {code: InternalError, messageId: InternalError}}\n")
			linked := machines.Replace("machines/plain.yaml", "FirmwareVersion: \"1.0\"}",
				"FirmwareVersion: \"1.0\", LogServices: {\"@odata.id\": /redfish/v1/Managers/1/LogServices}}")
			dir := probed(t, "plain", direct, linked)
			got := of(fragments(t, proposals(t, dir)), characterize.ErrorForm)
			i := slices.IndexFunc(got, func(f fragment) bool { return f.At == "/defaults/errors/envelope" })
			if i < 0 || got[i].YAML != "" || len(got[i].Judgements) != 1 ||
				!slices.Equal(got[i].Needs, []string{"error-envelope"}) {
				t.Errorf("proposals %+v, want the envelope judged, waiting on its capability", got)
			}
		})
		t.Run("a family that states them is proposed none", func(t *testing.T) {
			dir := stating(t, probed(t, "plain"), `  errors:
    envelope: {value: direct, from: manual}
    code: {value: Base.1.4.0., from: manual}
    messageId: {value: Base.1.4., from: manual}
`)
			if got := of(fragments(t, proposals(t, dir)), characterize.ErrorForm); len(got) != 0 {
				t.Errorf("proposals %+v, want none", got)
			}
		})
		t.Run("the forms proposed close the gaps", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain"), characterize.ErrorForm)
		})
	})

	t.Run("T-ROOST-051", func(t *testing.T) {
		const inlet = "/redfish/v1/Chassis/1/Sensors/Inlet#/Reading"
		unbound := func(t *testing.T) string {
			dir := scaffoldProbed(t, "relay")
			set := string(readFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			hw := string(readFile(t, dir, "platforms/scaf/hardware.yaml"))
			row := "  - at: \"" + inlet + "\"\n    source: \"q:chassis.chassis-1-sensors-inlet-reading\"\n"
			sig := "  chassis.chassis-1-sensors-inlet-reading:\n    from: \"24.5\"\n    kind: temperature\n"
			if !strings.Contains(set, row) || !strings.Contains(hw, sig) {
				t.Fatalf("the scaffold does not bind the inlet as the test takes it to:\n%s\n%s", set, hw)
			}
			writeFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", strings.Replace(set, row, "", 1))
			writeFile(t, dir, "platforms/scaf/hardware.yaml", strings.Replace(hw, sig, "", 1))
			return dir
		}
		t.Run("a gauge no row binds is proposed a signal at its reading and a row in its controller's set", func(t *testing.T) {
			fs := of(fragments(t, proposals(t, unbound(t))), characterize.Quantity)
			sig := yamlOf(fs, characterize.Quantity, "/signals/chassis.chassis-1-sensors-inlet-reading")
			if sig != "from: \"24.5\"\nkind: temperature\n" {
				t.Errorf("signal %q, want the captured reading and what it is", sig)
			}
			if slices.ContainsFunc(fs, func(f fragment) bool { return f.At == "/components/chassis" }) {
				t.Errorf("proposals %+v, want no chassis where the tree has one", fs)
			}
			i := slices.IndexFunc(fs, func(f fragment) bool {
				return f.File == "platforms/scaf/controllers/bmc/L1.yaml" && strings.Contains(f.YAML, inlet)
			})
			want := "- at: \"" + inlet + "\"\n  source: \"q:chassis.chassis-1-sensors-inlet-reading\"\n  form: as-captured\n"
			if i < 0 || fs[i].At != "/stated" || fs[i].YAML != want {
				t.Errorf("proposals %+v, want the row\n%s", fs, want)
			}
		})
		t.Run("a counter is proposed a counter signal, judged for its rate, in the set of the controller that shows it",
			func(t *testing.T) {
				fs := of(fragments(t, proposals(t, unbound(t))), characterize.Quantity)
				sig := slices.IndexFunc(fs, func(f fragment) bool { return strings.HasSuffix(f.At, "rxbytes") })
				if sig < 0 || fs[sig].YAML != "from: \"counter(0)\"\n" || len(fs[sig].Judgements) != 2 {
					t.Errorf("proposals %+v, want the counter judged for its rate and for the row that resets it", fs)
				}
				row := slices.IndexFunc(fs, func(f fragment) bool { return strings.Contains(f.YAML, "RXBytes") })
				if row < 0 || fs[row].File != "platforms/scaf/controllers/satellite/L1.yaml" {
					t.Errorf("proposals %+v, want the row in the set of the relayed controller that shows it", fs)
				}
			})
		t.Run("a relay level no set could be named by is judged, and no row proposed", func(t *testing.T) {
			dir := unbound(t)
			set := string(readFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			if !strings.Contains(set, "satellite: L1\n") {
				t.Fatal("the set names no level of the relay to change")
			}
			writeFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", strings.Replace(set, "satellite: L1\n",
				"satellite: ../L1\n", 1))
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.File == "platforms/scaf/controllers/satellite" })
			if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
				slices.ContainsFunc(fs, func(f fragment) bool { return strings.Contains(f.File, "..") }) {
				t.Errorf("proposals %+v, want the relay's row judged for its level", fs)
			}
		})
		t.Run("a counter a row of the table holds takes its resets from it", func(t *testing.T) {
			dir := unbound(t)
			hw := string(readFile(t, dir, "platforms/scaf/hardware.yaml"))
			writeFile(t, dir, "platforms/scaf/hardware.yaml", hw+
				"counters:\n  link: {signals: [\"chassis.*rxbytes\"], lives: machine, resetOn: [ac-loss]}\n")
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			for _, c := range []struct {
				suffix string
				judged int
			}{{"rxbytes", 1}, {"txbytes", 2}} {
				i := slices.IndexFunc(fs, func(f fragment) bool { return strings.HasSuffix(f.At, c.suffix) })
				if i < 0 || len(fs[i].Judgements) != c.judged {
					t.Errorf("proposals %+v, want the %s counter judged %d times: for its rate, and where no row holds it, "+
						"for its resets", fs, c.suffix, c.judged)
				}
			}
			closes(t, dir, characterize.Quantity)
		})
		t.Run("a gauge whose every name a counter row's pattern takes is judged, not numbered without end", func(t *testing.T) {
			counted := func(t *testing.T, dir, pattern string) {
				hw := string(readFile(t, dir, "platforms/scaf/hardware.yaml"))
				writeFile(t, dir, "platforms/scaf/hardware.yaml", hw+
					"counters:\n  link: {signals: [\""+pattern+"\"], lives: machine, resetOn: [ac-loss]}\n")
			}
			// A roost check takes: the counters bound, the gauge not, and a row whose pattern holds the counters and
			// every name of the gauge but no bound gauge.
			taken := unbound(t)
			applied(t, taken, proposals(t, taken))
			set := string(readFile(t, taken, "platforms/scaf/controllers/bmc/L1.yaml"))
			hw := string(readFile(t, taken, "platforms/scaf/hardware.yaml"))
			writeFile(t, taken, "platforms/scaf/controllers/bmc/L1.yaml", regexp.MustCompile(
				`(?m)^ *- at: "`+regexp.QuoteMeta(inlet)+`"\n +source: "[^"]*"\n +form: as-captured\n`).ReplaceAllString(set, ""))
			writeFile(t, taken, "platforms/scaf/hardware.yaml", regexp.MustCompile(
				`(?m)^ +chassis\.chassis-1-sensors-inlet-reading:\n +from: "[^"]*"\n +kind: temperature\n`).
				ReplaceAllString(hw, ""))
			counted(t, taken, "chassis.[cs][hy]*[st]-[ib]*")
			if code, said := check(t, taken); code != 0 {
				t.Fatalf("roost check exited %d on the roost the case needs: %s", code, said)
			}
			for name, dir := range map[string]string{"a prefix": unbound(t), "the gauge's own name": unbound(t),
				"a roost check takes": taken} {
				switch name {
				case "a prefix":
					counted(t, dir, "chassis.*")
				case "the gauge's own name":
					counted(t, dir, "chassis.chassis-1-sensors-inlet*")
				}
				fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
				i := slices.IndexFunc(fs, func(f fragment) bool { return strings.Contains(f.At, "inlet-reading") })
				if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
					slices.ContainsFunc(fs, func(f fragment) bool { return strings.Contains(f.YAML, inlet) }) {
					t.Errorf("%s: proposals %+v, want the inlet judged, with no signal or row", name, fs)
				}
			}
		})
		t.Run("a measure a row binds is proposed nothing", func(t *testing.T) {
			for _, f := range fragments(t, proposals(t, scaffoldProbed(t, "relay"))) {
				if strings.Contains(f.At+f.YAML, "inlet") || strings.Contains(f.YAML, "Inlet") {
					t.Errorf("proposal %+v, want none of the bound inlet", f)
				}
			}
		})
		t.Run("the signals and rows proposed close the gaps", func(t *testing.T) {
			closes(t, unbound(t), characterize.Quantity)
		})
		t.Run("a reading no signal can hold is judged, and proposed no value", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay", machines.Replace("machines/relay.yaml", "Reading: 24.5, ReadingUnits",
				"Reading: 24.1234567, ReadingUnits"))
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/signals/chassis.chassis-1-sensors-inlet-reading" })
			if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 {
				t.Errorf("proposals %+v, want the inlet judged with no value", fs)
			}
			if slices.ContainsFunc(fs, func(f fragment) bool {
				return strings.HasSuffix(f.YAML, "inlet-reading\"\n  form: as-captured\n")
			}) {
				t.Errorf("proposals %+v, want no row for a signal not proposed", fs)
			}
		})
		t.Run("a tree with no chassis is proposed one for the signals", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay")
			hw := string(readFile(t, dir, "platforms/scaf/hardware.yaml"))
			const chassis = "  chassis:\n    kind: chassis\n"
			if !strings.Contains(hw, chassis) {
				t.Fatalf("the scaffold's hardware holds no chassis as the test takes it to:\n%s", hw)
			}
			cut := strings.Replace(hw, chassis, "", 1)
			from, to := strings.Index(cut, "signals:\n"), strings.Index(cut, "wiring:\n")
			if from < 0 || to < from {
				t.Fatalf("the scaffold's hardware holds no signals before its wiring:\n%s", hw)
			}
			cut = cut[:from] + cut[to:]
			writeFile(t, dir, "platforms/scaf/hardware.yaml", cut)
			set := string(readFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			writeFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", regexp.MustCompile(
				`(?m)^  - at: "[^"]*"\n    source: "q:[^"]*"\n`).ReplaceAllString(set, ""))
			got := yamlOf(fragments(t, proposals(t, dir)), characterize.Quantity, "/components/chassis")
			if got != "kind: chassis\n" {
				t.Errorf("chassis %q, want one proposed once", got)
			}
			closes(t, dir, characterize.Quantity)
		})
	})

	t.Run("T-ROOST-052", func(t *testing.T) {
		untagged := func(t *testing.T) string {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "cap")
			authortest.Tag(t, dir, "cap", "psu2-pulled")
			if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			set := string(readFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml"))
			writeFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml", strings.NewReplacer(
				"    levels:\n      satellite: L1\n", "", "    states: [psu2-pulled]\n", "").Replace(set))
			if err := os.Remove(filepath.Join(dir, "platforms/scaf/states.yaml")); err != nil {
				t.Fatal(err)
			}
			return dir
		}
		t.Run("the states and levels a capture shows are proposed for its entry, and its states declared", func(t *testing.T) {
			fs := fragments(t, proposals(t, untagged(t)))
			if got := yamlOf(fs, characterize.State, "/captures/0/states"); got != "[psu2-pulled]\n" {
				t.Errorf("states %q, want the capture's", got)
			}
			if got := yamlOf(fs, characterize.Level, "/captures/0/levels/satellite"); got != "L1\n" {
				t.Errorf("level %q, want the relay's as captured", got)
			}
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.File == "platforms/scaf/states.yaml" })
			if i < 0 || fs[i].Mode != "create" || !strings.Contains(fs[i].YAML, "  psu2-pulled:\n") ||
				len(fs[i].Judgements) != 1 {
				t.Errorf("proposals %+v, want the tree's states declared, judged for what each is", fs)
			}
		})
		t.Run("a state the tree's declarations lack is added to them", func(t *testing.T) {
			dir := untagged(t)
			writeFile(t, dir, "platforms/scaf/states.yaml", "apiVersion: roost/v1\nkind: States\nentries:\n  other: {what: x}\n")
			fs := of(fragments(t, proposals(t, dir)), characterize.State)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.File == "platforms/scaf/states.yaml" })
			if i < 0 || fs[i].Mode != "at" || fs[i].At != "/entries/psu2-pulled" {
				t.Errorf("proposals %+v, want the state added to the declarations", fs)
			}
		})
		t.Run("an entry that tags them is proposed nothing", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "cap")
			authortest.Tag(t, dir, "cap", "psu2-pulled")
			if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatal(err)
			}
			fs := fragments(t, proposals(t, dir))
			if got := slices.Concat(of(fs, characterize.State), of(fs, characterize.Level)); len(got) != 0 {
				t.Errorf("proposals %+v, want none", got)
			}
		})
		t.Run("what is proposed closes the gaps", func(t *testing.T) {
			closes(t, untagged(t), characterize.State, characterize.Level)
		})
	})

	t.Run("T-ROOST-053", func(t *testing.T) {
		t.Run("answers of a family with no fingerprint are listed, and the marks that name the BMC proposed", func(t *testing.T) {
			dir := probed(t, "plain")
			if got := gapsOf(t, dir, characterize.Fingerprint); !slices.Equal(got,
				[]string{"fingerprint /fingerprint/controllers"}) {
				t.Errorf("gaps %v, want the answers no controller is named of", got)
			}
			got := of(fragments(t, proposals(t, dir)), characterize.Fingerprint)
			if len(got) != 1 || got[0].At != "/fingerprint/controllers/bmc" || got[0].YAML != "etag: 16\n" {
				t.Errorf("proposals %+v, want the BMC's tag digits", got)
			}
		})
		t.Run("answers the stated marks name no controller of are judged, and nothing proposed", func(t *testing.T) {
			// The marks are of controllers other than the BMC, whose marks a proposal could otherwise add.
			for marks, want := range map[string]string{
				"far: {etag: 12}": " quoted hex of 16 digits, which no marks state",
				"far: {etag: 16, charset: true}\n    odd: {etag: 12, charset: false}": " quoted hex of 16 digits, as the " +
					"marks state, whose other headers do not agree",
			} {
				// The second page is one the machine refuses, which is no answer to name a controller of.
				dir := restated(t, probed(t, "plain", paged), "roles:", "fingerprint:\n  controllers:\n    "+marks+"\nroles:")
				got := of(fragments(t, proposals(t, dir)), characterize.Fingerprint)
				if len(got) != 1 || got[0].YAML != "" || len(got[0].Judgements) != 1 ||
					!strings.Contains(got[0].Judgements[0], want) {
					t.Errorf("%s: proposals %+v, want a judgement alone, by the shape of their tags", marks, got)
					continue
				}
				counted := 0
				for _, n := range regexp.MustCompile(`(?:: |, )([0-9]+) `).FindAllStringSubmatch(got[0].Judgements[0], -1) {
					c, _ := strconv.Atoi(n[1])
					counted += c
				}
				if counted != got[0].Count {
					t.Errorf("%s: %d answers counted by shape, of a gap of %d: %s", marks, counted, got[0].Count,
						got[0].Judgements[0])
				}
			}
		})
		t.Run("a family whose marks name every answer's controller has no gap", func(t *testing.T) {
			dir := probed(t, "relay")
			if got := gapsOf(t, dir, characterize.Fingerprint); len(got) != 0 {
				t.Errorf("gaps %v, want none", got)
			}
		})
		t.Run("the marks proposed close the gap", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain"), characterize.Fingerprint)
		})
	})

	t.Run("T-ROOST-054", func(t *testing.T) {
		t.Run("an inventory member naming the BMC image under a family with no key rule is listed, and the rule waits on "+
			"the roles whose paths are a unit's own", func(t *testing.T) {
			dir := probed(t, machines.RackmountName)
			if got := gapsOf(t, dir, characterize.ImageKey); !slices.Equal(got, []string{"image-key /key/image"}) {
				t.Errorf("gaps %v, want the image key", got)
			}
			fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
			const bmc = "\"/redfish/v1/UpdateService/FirmwareInventory/BMC\"\n"
			if got := yamlOf(fs, characterize.ImageKey, "/roles/image"); got != bmc {
				t.Errorf("image role %q, want the inventory member", got)
			}
			for _, at := range []string{"/roles/system", "/roles/chassis", "/key/image", "/key/model", "/key/board"} {
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
				if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
					strings.HasPrefix(at, "/key/") && !strings.Contains(fs[i].Judgements[0], "roles system, chassis,") {
					t.Errorf("proposals %+v, want %s judged and nothing proposed", fs, at)
				}
			}
		})
		t.Run("the key of each set that names the capture is proposed with the rule", func(t *testing.T) {
			dir := scaffoldProbed(t, "plain", inventoried("{Name: BMC Firmware, Version: IMG-4.1, "+related+"}",
				"{Name: BIOS, Version: B2}")...)
			fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
			if got := yamlOf(fs, characterize.ImageKey, "/key/model"); got != "role: system\npointer: \"/Model\"\n" {
				t.Errorf("model %q, want it read through the role the family gives its system", got)
			}
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/key" })
			if i < 0 || fs[i].YAML != "image:\n  version: IMG-4.1\n" || len(fs[i].Judgements) != 0 {
				t.Errorf("proposals %+v, want the set's key with the version the rule cuts from the capture", fs)
			}
			closes(t, dir, characterize.ImageKey, characterize.Unkeyed)
		})
		t.Run("members that could each name the image by no version, beside no manager that names one, are judged",
			func(t *testing.T) {
				dir := probed(t, "plain", append(inventoried("{Name: BMC Firmware, Version: IMG L4, "+related+", Oem: "+
					"{\"@odata.id\": /redfish/v1/UpdateService/FirmwareInventory/BIOS}}",
					"{Name: BIOS, Version: B 2, "+related+"}"), managed("one"))...)
				fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
				if len(fs) != 1 || fs[0].At != "/key/image" || fs[0].YAML != "" || len(fs[0].Judgements) != 1 ||
					!strings.Contains(fs[0].Judgements[0], "2 inventory members") ||
					!strings.Contains(fs[0].Judgements[0], "2 give no dotted version") {
					t.Errorf("proposals %+v, want the rule judged with what the members show, and nothing proposed", fs)
				}
			})
		t.Run("a member whose body is broken is not read for the image", func(t *testing.T) {
			const bmc = "/redfish/v1/UpdateService/FirmwareInventory/BMC"
			dir := probed(t, machines.RackmountName)
			authortest.Broken(t, dir, "", machines.RackmountName, "cap", bmc)
			for _, f := range of(fragments(t, proposals(t, dir)), characterize.ImageKey) {
				if strings.Contains(f.YAML, bmc) {
					t.Errorf("proposed %s at %s, the broken member", f.YAML, f.At)
				}
			}
		})
		t.Run("a family with a key rule has no gap", func(t *testing.T) {
			if got := gapsOf(t, probed(t, "relay"), characterize.ImageKey); len(got) != 0 {
				t.Errorf("gaps %v, want none", got)
			}
		})
	})

	t.Run("T-ROOST-055", func(t *testing.T) {
		t.Run("a collection captured in pages is listed, and its page size proposed", func(t *testing.T) {
			dir := probed(t, "plain", paged)
			want := "/defaults/queries/perPage/ComputerSystemCollection"
			if got := gapsOf(t, dir, characterize.PageSize); !slices.Equal(got, []string{"page-size " + want}) {
				t.Errorf("gaps %v, want the collection's page size", got)
			}
			if got := yamlOf(fragments(t, proposals(t, dir)), characterize.PageSize, want); got != "value: 1\nfrom: capture\n" {
				t.Errorf("proposed %q, want the members of its page", got)
			}
		})
		t.Run("a page whose link gives no step is judged, and proposed no size", func(t *testing.T) {
			fs := of(fragments(t, proposals(t, probed(t, "plain", paged, stepping("$skiptoken=1")))), characterize.PageSize)
			if len(fs) != 1 || fs[0].YAML != "" || len(fs[0].Judgements) != 1 {
				t.Errorf("proposals %+v, want the size judged with no value", fs)
			}
		})
		t.Run("a collection in one answer, or of a type whose page size is stated, has no gap", func(t *testing.T) {
			for _, dir := range []string{probed(t, "plain"), stating(t, probed(t, "plain", paged),
				"  queries:\n    perPage: {ComputerSystemCollection: {value: 1, from: manual}}\n")} {
				if got := gapsOf(t, dir, characterize.PageSize); len(got) != 0 {
					t.Errorf("gaps %v, want none", got)
				}
			}
		})
		t.Run("the page size proposed closes the gap", func(t *testing.T) {
			closes(t, scaffoldProbed(t, "plain", paged), characterize.PageSize)
		})
	})

	t.Run("T-ROOST-062", func(t *testing.T) {
		const broken = "/redfish/v1/Managers/1"
		defected := func(t *testing.T, written bool) string {
			dir := probed(t, "plain")
			if written {
				if _, err := scaffold(t.Context(),
					characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
			}
			authortest.Broken(t, dir, "", "plain", "cap", broken)
			return dir
		}
		t.Run("a body no set declares is listed where the set would declare it, and the rest of the capture is gapped",
			func(t *testing.T) {
				all, err := find(characterize.Request{Roost: defected(t, true), Capture: "cap"})
				if err != nil {
					t.Fatalf("Find = %v, want the capture's gaps", err)
				}
				const set = "platforms/scaf/controllers/bmc/L1.yaml"
				want := characterize.Gap{Class: characterize.Defect, File: set, Pointer: broken, Count: 1}
				if gs := all[0].Gaps; !slices.Contains(gs, want) ||
					!slices.ContainsFunc(gs, func(g characterize.Gap) bool { return g.Class == characterize.AnswerForm }) {
					t.Errorf("gaps %+v, want %+v among the capture's other gaps", gs, want)
				}
			})
		t.Run("a strict capture has no defect gap", func(t *testing.T) {
			if got := gapsOf(t, scaffoldProbed(t, "plain"), characterize.Defect); len(got) != 0 {
				t.Errorf("gaps %v, want none", got)
			}
		})
		t.Run("the declaration is proposed in the set's entry for the capture", func(t *testing.T) {
			got := yamlOf(fragments(t, proposals(t, defected(t, true))), characterize.Defect, "/captures/0/defects")
			if want := "- path: \"" + broken + "\"\n  breaks: duplicate-name\n"; got != want {
				t.Errorf("proposed %q, want %q", got, want)
			}
		})
		t.Run("a capture no set names is judged, as the entry that lists it declares the body", func(t *testing.T) {
			fs := of(fragments(t, proposals(t, defected(t, false))), characterize.Defect)
			want := []string{"no set names the capture: the entry that lists it declares the body, as tyto roost scaffold and " +
				"the proposal of an untagged capture write it"}
			if len(fs) != 1 || fs[0].File != "-" || fs[0].YAML != "" || !slices.Equal(fs[0].Judgements, want) {
				t.Errorf("proposals %+v, want no value and the judgement %q", fs, want)
			}
		})
		t.Run("serve refuses the capture until the proposal declares it, and then serves it", func(t *testing.T) {
			dir := defected(t, true)
			if code, said := serveExit(t, dir, "scaf"); code != int(exit.Policy) ||
				!strings.Contains(said, importer.ErrStrict.Error()) {
				t.Errorf("serve exited %d: %s; want the undeclared defect refused", code, said)
			}
			closes(t, dir, characterize.Defect)
			serve(t, dir, "scaf")
		})
		t.Run("a path a line could not print is listed as shown, and declared as captured", func(t *testing.T) {
			const odd = "/redfish/v1/Chassis/1/Temp(1)"
			from := machines.Crafted(t, machines.Replace("machines/plain.yaml",
				`body: {Name: Chassis, ChassisType: RackMount, PowerState: "On"}`,
				`body: {Name: Chassis, ChassisType: RackMount, PowerState: "On", Oem: {"@odata.id": "`+odd+`"}}
  - path: "`+odd+`"
    style: bmc
    allow: GET
    build: Chassis
    version: v1_29_0
    body: {Name: Odd, ChassisType: RackMount}`))
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, from, "plain", "cap")
			if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			authortest.Broken(t, dir, from, "plain", "cap", odd)
			if got := gapsOf(t, dir, characterize.Defect); !slices.Equal(got, []string{"defect /redfish/v1/Chassis/1/Temp?1?"}) {
				t.Errorf("gaps %v, want the path as a line shows it", got)
			}
			got := yamlOf(fragments(t, proposals(t, dir)), characterize.Defect, "/captures/0/defects")
			if want := "- path: \"" + odd + "\"\n  breaks: duplicate-name\n"; got != want {
				t.Errorf("proposed %q, want %q", got, want)
			}
		})
		t.Run("an unauthorised answer whose body is broken is judged, and proposed no form", func(t *testing.T) {
			dir := probed(t, "plain", machines.Replace("machines/plain.yaml",
				`unauthorized: {status: 401, form: error, error: {code: GeneralError, messageId: ResourceAtUriUnauthorized, `+
					`args: ["${path}", Unauthorized]}}`,
				`unauthorized: {status: 401, form: error, body: '{"error":{"code":"Base.1.4.0.GeneralError",`+
					`"code":"Base.1.4.0.GeneralError"}}'}`))
			const at = "/defaults/sessions/unauthorized"
			fs := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
			if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 2 ||
				!strings.Contains(fs[i].Judgements[0], "duplicate-name") {
				t.Errorf("proposals %+v, want the answer judged for its broken body", fs)
			}
		})
	})

	t.Run("T-ROOST-056", func(t *testing.T) {
		codeOf := func(t *testing.T, dir string) []fragment {
			return slices.DeleteFunc(of(fragments(t, proposals(t, dir)), characterize.ErrorForm), func(f fragment) bool {
				return !strings.HasPrefix(f.At, "/defaults/errors/code")
			})
		}
		t.Run("a value stated provisional that the captures show is proposed from the capture, its value kept",
			func(t *testing.T) {
				dir := stating(t, probed(t, "plain"), "  errors:\n    code: {value: Base.1.4.0., from: provisional}\n")
				got := codeOf(t, dir)
				if len(got) != 1 || got[0].Mode != "replaces" || got[0].At != "/defaults/errors/code/from" ||
					got[0].YAML != "capture\n" || len(got[0].Judgements) != 1 {
					t.Errorf("proposals %+v, want the stated code's from replaced with capture", got)
				}
			})
		t.Run("a value stated emulated that the captures do not show is replaced whole", func(t *testing.T) {
			dir := stating(t, probed(t, "plain"), "  errors:\n    code: {value: Base.1.9.0., from: emulated}\n")
			got := codeOf(t, dir)
			if len(got) != 1 || got[0].Mode != "replaces" || got[0].At != "/defaults/errors/code" ||
				got[0].YAML != "value: Base.1.4.0.\nfrom: capture\n" || len(got[0].Judgements) != 1 {
				t.Errorf("proposals %+v, want the stated code replaced with the captured one", got)
			}
		})
		t.Run("a value stated from a capture or by hand is never proposed again, even where the captures differ",
			func(t *testing.T) {
				for _, from := range []string{"capture", "manual"} {
					dir := stating(t, probed(t, "plain"), "  errors:\n    code: {value: Base.1.9.0., from: "+from+"}\n")
					if got := codeOf(t, dir); len(got) != 0 {
						t.Errorf("from %s: proposals %+v, want none", from, got)
					}
				}
			})
		t.Run("a value the capture's image entry states provisional is proposed where it is stated", func(t *testing.T) {
			dir := probed(t, "levels", erring("Base.1.1.", "Base.1.1.")...)
			edited(t, dir, "families/levels.yaml", "      errors:\n        members: {ManagerCollection: {value: empty, "+
				"from: manual}}\n", "      errors:\n        code: {value: Base.1.1., from: provisional}\n"+
				"        members: {ManagerCollection: {value: empty, from: manual}}\n")
			got := slices.DeleteFunc(of(fragments(t, proposals(t, dir)), characterize.ErrorForm), func(f fragment) bool {
				return f.YAML == ""
			})
			if len(got) != 1 || got[0].Mode != "replaces" || got[0].At != "/images/0/profile/errors/code/from" ||
				got[0].YAML != "capture\n" {
				t.Errorf("proposals %+v, want the image entry's code from the capture", got)
			}
		})
		t.Run("a stated answer keeps what it states of a header the capture shows no form of, and is replaced whole",
			func(t *testing.T) {
				const at = "/defaults/sessions/unauthorized"
				dir := probed(t, "plain")
				shown := yamlOf(fragments(t, proposals(t, dir)), characterize.AnswerForm, at)
				if !strings.Contains(shown, "[Date, \"\"]") {
					t.Fatalf("the unauthorised answer proposed:\n%s\nleaves no date blank, so the test shows nothing", shown)
				}
				stated := strings.Replace(strings.Replace(shown, "[Date, \"\"]", "[Date, lab]", 1), "from: capture",
					"from: provisional", 1)
				putYAML(t, dir, "families/plain.yaml", at, stated)
				got := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
				i := slices.IndexFunc(got, func(f fragment) bool { return strings.HasPrefix(f.At, at) })
				if i < 0 || got[i].At != at || got[i].Mode != "replaces" || !strings.Contains(got[i].YAML, "[Date, lab]") ||
					!strings.HasSuffix(got[i].YAML, "from: capture\n") || !slices.ContainsFunc(got[i].Judgements,
					func(j string) bool { return strings.HasSuffix(j, "kept as the family states them: Date") }) {
					t.Errorf("proposals %+v, want the answer replaced whole, its date kept as stated", got)
				}
			})
		t.Run("what is proposed again closes the gaps", func(t *testing.T) {
			closes(t, stating(t, scaffoldProbed(t, "plain"), "  errors:\n    code: {value: Base.1.4.0., from: provisional}\n"+
				"    messageId: {value: Base.1.9., from: emulated}\n"), characterize.ErrorForm)
		})
	})

	t.Run("T-ROOST-057", func(t *testing.T) {
		t.Run("a capture read as the baseline targets a new family on it, named for the capture", func(t *testing.T) {
			fs := fragments(t, proposals(t, probed(t, machines.RackmountName)))
			if len(fs) == 0 || fs[0].Mode != "create" || fs[0].File != "families/cap.yaml" ||
				fs[0].YAML != "apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\n" ||
				fs[0].Then != "tyto capture tag --in captures/sanitized/cap --family cap" {
				t.Fatalf("first proposal %+v, want a new family on the baseline, and the tag that reads the capture as it", fs)
			}
			for _, f := range fs[1:] {
				if f.File != "-" && (f.File != "families/cap.yaml" || f.Mode == "create") {
					t.Errorf("proposal %+v, want it in the new family", f)
				}
			}
		})
		t.Run("a capture read as a family of the roost targets that family", func(t *testing.T) {
			fs := fragments(t, proposals(t, probed(t, "plain")))
			if len(fs) == 0 {
				t.Fatal("no proposals, so the test shows nothing")
			}
			for _, f := range fs {
				if f.File != "-" && (f.Mode == "create" || f.File != "families/plain.yaml") {
					t.Errorf("proposal %+v, want it in the roost's family", f)
				}
			}
		})
		// tagged runs the command a proposal says to run once it is in, from the roost's directory.
		tagged := func(t *testing.T, dir, then string) {
			var stdout, stderr bytes.Buffer
			args := strings.Fields(then)
			args[4] = filepath.Join(dir, args[4])
			if code := command.Main(args[1:], &stdout, &stderr); code != 0 {
				t.Fatalf("%v exited %d: %s", args, code, stderr.String())
			}
		}
		t.Run("a scaffolded tree on the baseline is proposed onto the new family", func(t *testing.T) {
			fs := fragments(t, proposals(t, scaffoldProbed(t, machines.RackmountName)))
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.File == "platforms/scaf/topology.yaml" })
			if i < 0 || fs[i].Mode != "replaces" || fs[i].At != "/controllers/bmc/family" || fs[i].YAML != "cap\n" {
				t.Errorf("proposals %+v, want the tree's controller moved onto the new family", fs)
			}
		})
		// byHand writes the paths the proposals leave to the characteriser: the mockup's system and chassis, whose ids may
		// be a unit's own, as the capture names them; the sanitizer renames the system's.
		byHand := func(t *testing.T, dir string) {
			for role, under := range map[string]string{"system": "Systems", "chassis": "Chassis"} {
				m := regexp.MustCompile(`"url":"(/redfish/v1/` + under + `/[^/"?]+)"`).FindSubmatch(
					readFile(t, dir, "captures/sanitized/cap/requests.jsonl"))
				if m == nil {
					t.Fatalf("the capture holds no %s to name", role)
				}
				settled(t, dir, "families/cap.yaml", "/roles/"+role, string(m[1]))
			}
		}
		t.Run("the proposals of a scaffolded capture, applied and tagged as printed, leave a roost check takes",
			func(t *testing.T) {
				dir := scaffoldProbed(t, machines.RackmountName)
				text := proposals(t, dir)
				applied(t, dir, text)
				tagged(t, dir, fragments(t, text)[0].Then)
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d with the proposals in as printed: %s", code, said)
				}
			})
		t.Run("the new family, the capture tagged with it, closes the gaps of a scaffolded capture", func(t *testing.T) {
			dir := scaffoldProbed(t, machines.RackmountName)
			text := proposals(t, dir)
			applied(t, dir, text)
			byHand(t, dir)
			tagged(t, dir, fragments(t, text)[0].Then)
			applied(t, dir, proposals(t, dir))
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d: %s", code, said)
			}
			if got := gapsOf(t, dir, characterize.AnswerForm, characterize.Fingerprint, characterize.ImageKey); len(got) != 0 {
				t.Errorf("gaps %v left", got)
			}
		})
		t.Run("proposed again before the tag, a set's key that is in is proposed nothing", func(t *testing.T) {
			changes := append(inventoried("{Name: BMC Firmware, Version: IMG-4.1, "+related+"}", "{Name: BIOS, Version: B2}"),
				machines.Replace("machines/plain.yaml", "\nfamily: plain\n", "\nfamily: dmtf\n"))
			dir := scaffoldProbed(t, "plain", changes...)
			const set = "platforms/scaf/controllers/bmc/L1.yaml"
			text := proposals(t, dir)
			if yamlOf(fragments(t, text), characterize.ImageKey, "/key") == "" {
				t.Fatal("no set key is proposed of the baseline capture, so the test shows nothing")
			}
			applied(t, dir, text)
			if fs := fragments(t, proposals(t, dir)); slices.ContainsFunc(fs, func(f fragment) bool {
				return f.File == set && f.At == "/key"
			}) {
				t.Errorf("proposals %+v, want no set key while the tag waits", fs)
			}
		})
		t.Run("proposed again before the tag, the capture is proposed the tag alone, nothing as stated", func(t *testing.T) {
			dir := scaffoldProbed(t, machines.RackmountName)
			applied(t, dir, proposals(t, dir))
			byHand(t, dir)
			fs := fragments(t, proposals(t, dir))
			if slices.ContainsFunc(fs, func(f fragment) bool { return strings.HasPrefix(f.At, "/key") }) {
				t.Errorf("proposals %+v, want no key, of the family or of the set, while the tag waits", fs)
			}
			var family []fragment
			for _, f := range fs {
				if f.File == "families/cap.yaml" {
					family = append(family, f)
				}
			}
			if len(family) != 1 || family[0].At != "-" || family[0].YAML != "" || len(family[0].Judgements) != 1 ||
				family[0].Then != "tyto capture tag --in captures/sanitized/cap --family cap" {
				t.Errorf("proposals %+v, want the tag alone for the new family", fs)
			}
			tagged(t, dir, family[0].Then)
			got := fragments(t, proposals(t, dir))
			if slices.ContainsFunc(got, func(f fragment) bool { return f.File == "families/cap.yaml" && f.Then != "" }) ||
				yamlOf(got, characterize.ImageKey, "/key/model") == "" {
				t.Errorf("proposals %+v, want the key the roles now give, and no tag, once the capture is read as it", got)
			}
		})
	})

	t.Run("T-ROOST-058", func(t *testing.T) {
		marker := markers[0]
		dir := authortest.Empty(t)
		authortest.Probed(t, dir, planted(t, machines.Replace("machines/plain.yaml",
			`headers: [[Content-Type, "${type}"], [Content-Length, "${length}"], [OData-Version, "4.0"]`,
			`headers: [[Content-Type, "${type}"], [Content-Length, "${length}"], [OData-Version, "`+marker+`"], `+
				`[X-Mark, "`+marker+`"]`)), "plain", "cap")
		for _, held := range []string{"bodies/1.json", "requests.jsonl"} {
			if data, err := os.ReadFile(filepath.Join(dir, "captures/sanitized/cap", held)); err != nil ||
				!bytes.Contains(data, []byte(marker)) {
				t.Fatalf("the marker is not in %s of the capture, so the test shows nothing", held)
			}
		}
		text := proposals(t, dir)
		if !strings.Contains(text, "/defaults/sessions/unauthorized") || !strings.Contains(text, "X-Mark") {
			t.Fatal("no unauthorised answer, with the header that held the marker, is proposed, so the test shows nothing")
		}
		if strings.Contains(text, marker) {
			t.Errorf("the marker, a value the capture holds, is in what is proposed")
		}
		t.Run("nor in a key, a role's path, a registry's name past its bound, or a date", func(t *testing.T) {
			// Long, as a registry's name is not, and plain enough that the sanitizer's scan leaves it.
			long := strings.Repeat("Leakmark", 8)
			renamed := func(dir string) error {
				file := filepath.Join(dir, "machines/plain.yaml")
				data, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				return os.WriteFile(file, []byte(strings.ReplaceAll(string(data), "/redfish/v1/Systems/1",
					"/redfish/v1/Systems/"+marker)), 0o600)
			}
			dir := scaffoldProbed(t, "plain", renamed, machines.Replace("machines/plain.yaml",
				"  - path: /redfish/v1/SessionService\n", `  - path: /redfish/v1/UpdateService/FirmwareInventory/BMC
    style: bmc
    allow: GET
    build: SoftwareInventory
    version: v1_15_0
    body: {Name: BMC Firmware, Version: "4.1.2 `+marker+`", RelatedItem: [{"@odata.id": /redfish/v1/Managers/1}]}
  - path: /redfish/v1/SessionService
`), machines.Replace("machines/plain.yaml", "SessionService: {\"@odata.id\": /redfish/v1/SessionService}",
				"SessionService: {\"@odata.id\": /redfish/v1/SessionService}\n      UpdateService: {\"@odata.id\": "+
					"/redfish/v1/UpdateService/FirmwareInventory/BMC}"),
				machines.Replace("machines/plain.yaml", "body: {Name: Chassis,", "body: {Name: Chassis, Model: C1,"),
				machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: S1\n"),
				machines.Replace("machines/plain.yaml", "{code: Base.1.4.0.,", "{code: "+long+".1.4.0.,"))
			held := map[string]bool{}
			walked := func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(p)
				held[marker] = held[marker] || bytes.Contains(data, []byte(marker))
				held[long] = held[long] || bytes.Contains(data, []byte(long))
				held["GMT"] = held["GMT"] || bytes.Contains(data, []byte(" GMT"))
				return err
			}
			if err := filepath.WalkDir(filepath.Join(dir, "captures/sanitized/cap"), walked); err != nil {
				t.Fatal(err)
			}
			if !held[marker] || !held[long] || !held["GMT"] {
				t.Fatalf("the capture holds %v of the planted values, so the test shows nothing", held)
			}
			text := proposals(t, dir)
			for _, channel := range []string{"# at: /key/image\n", "# at: /roles/system", "# at: /defaults/errors/code\n",
				"/defaults/sessions/unauthorized"} {
				if !strings.Contains(text, channel) {
					t.Fatalf("nothing is proposed %q, so the test shows nothing", channel)
				}
			}
			for _, planted := range []string{marker, long, " GMT"} {
				if strings.Contains(text, planted) {
					t.Errorf("%q, a value the capture holds, is in what is proposed", planted)
				}
			}
		})
	})
}

// rescaffold is the roost at dir with its tree scaf scaffolded again from the capture first, with the machine m beside it.
func rescaffold(t *testing.T, dir, m string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, "platforms/scaf")); err != nil {
		t.Fatal(err)
	}
	if _, err := scaffold(t.Context(),
		characterize.Request{Roost: dir, Capture: "first", Platform: "scaf", Machine: m}); err != nil {
		t.Fatalf("Scaffold = %v", err)
	}
}

// An untagged capture of the family, image and model of a tree's captures is proposed into the set of that tree its
// image keys, with the conditions and the declarations it shows, as scaffold lists a capture, where the tree takes the
// entry; where its model is not theirs or not shown, a capture the tree lists cannot be read, the tree would refuse the
// entry, it would show the conditions of a capture the set lists, or several sets fit it, it is judged, with no value.
func TestPlaced(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-082", func(t *testing.T) {
		const set = "platforms/scaf/controllers/bmc/L1.yaml"
		// tree is a roost whose tree scaf is scaffolded from the capture first that first makes, with what add makes beside it.
		tree := func(t *testing.T, first, add func(t *testing.T, dir string)) string {
			t.Helper()
			dir := authortest.Empty(t)
			first(t, dir)
			if _, err := scaffold(t.Context(),
				characterize.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			add(t, dir)
			return dir
		}
		// model gives the plain machine's system the model m.
		model := func(m string) machines.Change {
			return machines.Replace("machines/plain.yaml", "      Name: System\n", "      Name: System\n      Model: "+m+"\n")
		}
		s1 := machines.Crafted(t, model("S1"))
		probedAs := func(from, m, name string) func(t *testing.T, dir string) {
			return func(t *testing.T, dir string) { authortest.Probed(t, dir, from, m, name) }
		}
		plainS1, relay := probedAs(s1, "plain", "first"), probedAs("", "relay", "first")
		offAs := func(changes ...machines.Change) func(t *testing.T, dir string) {
			return func(t *testing.T, dir string) {
				authortest.CaptureOf(t, dir, machines.Crafted(t, append(changes, powerOf("Off"))...), "plain", "cap")
			}
		}
		off := offAs(model("S1"))
		unit := func(t *testing.T, dir string) {
			edited(t, dir, set, "  - sanitized: first\n", "  - sanitized: first\n    unit: u1\n")
		}
		relayAs := func(changes ...machines.Change) func(t *testing.T, dir string) {
			return func(t *testing.T, dir string) {
				unit(t, dir)
				authortest.Probed(t, dir, machines.Crafted(t, changes...), "relay", "cap")
			}
		}
		for _, c := range []struct {
			name       string
			first, add func(t *testing.T, dir string)
			want       string
		}{
			{"a capture of the host off", plainS1, off, "- sanitized: cap\n  hostPower: \"off\"\n"},
			{"a capture of a relay, beside a capture of another unit", relay, relayAs(),
				"- sanitized: cap\n  levels:\n    satellite: L1\n"},
			// The tree binds the host's power at the relay's system too, which answered nothing: it does not read the host off.
			{"a capture whose relay is dark, beside a tree that holds the relay", relay, func(t *testing.T, dir string) {
				authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap")
			}, "- sanitized: cap\n"},
			{"a capture of the model its family's key reads, whose first system gives another", relay,
				func(t *testing.T, dir string) {
					edited(t, dir, "families/relayed.yaml", "model: {role: system,", "model: {role: manager,")
					relayAs(machines.Replace("machines/relay.yaml", "Model: SYN-SYS-1", "Model: SYN-SYS-2"))(t, dir)
				}, "- sanitized: cap\n  levels:\n    satellite: L1\n"},
			{"a capture of one tree's model, beside a tree of another model on the same image", plainS1,
				func(t *testing.T, dir string) {
					authortest.Probed(t, dir, machines.Crafted(t, model("S2")), "plain", "second")
					if _, err := scaffold(t.Context(),
						characterize.Request{Roost: dir, Capture: "second", Platform: "other"}); err != nil {
						t.Fatalf("Scaffold = %v", err)
					}
					off(t, dir)
				}, "- sanitized: cap\n  hostPower: \"off\"\n"},
			{"a capture beside a set that lists a machine and a capture", plainS1, func(t *testing.T, dir string) {
				rescaffold(t, dir, "mach")
				off(t, dir)
			}, "- sanitized: cap\n  hostPower: \"off\"\n"},
			{"a capture with a body strict JSON refuses, which its entry declares", plainS1, func(t *testing.T, dir string) {
				authortest.Broken(t, dir, machines.Crafted(t, model("S1"), powerOf("Off")), "plain", "cap",
					"/redfish/v1/SessionService")
			}, "- sanitized: cap\n  defects:\n    - path: \"/redfish/v1/SessionService\"\n      breaks: duplicate-name\n" +
				"  hostPower: \"off\"\n"},
		} {
			t.Run(c.name+" is proposed into the set, and closes the gap", func(t *testing.T) {
				dir := tree(t, c.first, c.add)
				fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
				if len(fs) != 1 || fs[0].File != set || fs[0].Mode != "at" || fs[0].At != "/captures" || fs[0].YAML != c.want ||
					len(fs[0].Judgements) != 0 {
					t.Fatalf("proposed %+v, want %q at /captures of %s", fs, c.want, set)
				}
				closes(t, dir, characterize.Untagged, characterize.Unlinked, characterize.Defect)
			})
		}
		t.Run("a capture of the conditions of one the run proposes is judged, not proposed beside it", func(t *testing.T) {
			dir := tree(t, plainS1, off)
			authortest.CaptureOf(t, dir, machines.Crafted(t, model("S1"), powerOf("Off")), "plain", "cap2")
			all, err := propose(characterize.Request{Roost: dir})
			if err != nil || len(all) != 3 {
				t.Fatalf("Propose = %d captures, %v, want 3", len(all), err)
			}
			if fs := of(fragments(t, all[0].Text()), characterize.Untagged); len(fs) != 1 || fs[0].YAML == "" {
				t.Errorf("the first is proposed %+v, want it in the set", fs)
			}
			want := "the capture cap, which the run proposes into the set, shows the same conditions: where the two are of " +
				"separate units, tag each with its own (tyto capture tag --in captures/sanitized/<name> --unit <label>) " +
				"and give the entry listed its unit, then propose again; else list only one of them"
			if fs := of(fragments(t, all[1].Text()), characterize.Untagged); len(fs) != 1 || fs[0].YAML != "" ||
				!slices.Equal(fs[0].Judgements, []string{want}) {
				t.Errorf("the second is proposed %+v, want the judgement %q", fs, want)
			}
		})
		const other = "platforms/other/controllers/bmc/L1.yaml"
		modelled := "the capture's family and image fit " + set + ", but no capture its tree lists shows the capture's " +
			"system and chassis model"
		unread := "the capture first, which the tree lists, cannot be read to hold its model to the capture's: mend it, " +
			"or take it from the set"
		refused := "the tree refuses the entry: platform: controllers/bmc/L1.yaml names something that does not exist: "
		same := "the capture first, which the set lists, shows the same conditions: where the two are of separate units, " +
			"tag each with its own (tyto capture tag --in captures/sanitized/<name> --unit <label>) and give the entry " +
			"listed its unit, then propose again; else list only one of them"
		for _, c := range []struct {
			name       string
			first, add func(t *testing.T, dir string)
			why        string
		}{
			{"a capture of the image of the set's key but another model", plainS1, offAs(model("S2")), modelled},
			{"a capture that shows no model", plainS1, offAs(),
				"the capture shows no system or chassis model to hold to the captures of a tree"},
			{"a capture beside a tree whose capture has no report", plainS1, func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "captures/sanitized/first.sanitize-report.json")); err != nil {
					t.Fatal(err)
				}
				off(t, dir)
			}, unread},
			{"a capture beside a tree whose capture is not in the roost", plainS1, func(t *testing.T, dir string) {
				if err := os.RemoveAll(filepath.Join(dir, "captures/sanitized/first")); err != nil {
					t.Fatal(err)
				}
				off(t, dir)
			}, unread},
			{"a capture of the conditions of one the set lists", plainS1, probedAs(s1, "plain", "cap"), same},
			{"a capture several sets fit", plainS1, func(t *testing.T, dir string) {
				if _, err := scaffold(t.Context(),
					characterize.Request{Roost: dir, Capture: "first", Platform: "other"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				off(t, dir)
			}, "the sets " + other + ", " + set + " fit the capture and show its model: add it to the tree of its own platform"},
			{"a capture of a relay at a level the tree lacks", relay,
				relayAs(machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1}", "FirmwareVersion: SAT-L2}")),
				refused + "/captures/1/levels/satellite: a level the topology does not list"},
			{"a capture whose relay answered, beside a tree without the relay",
				func(t *testing.T, dir string) {
					authortest.CaptureOf(t, dir, machines.Own(t), "relay", "first", "early")
				},
				probedAs("", "relay", "cap"), "the capture shows the relay satellite, which the tree does not hold"},
			{"a capture whose relay is dark, beside a tree without the relay",
				func(t *testing.T, dir string) {
					authortest.CaptureOf(t, dir, machines.Own(t), "relay", "first", "early")
				},
				func(t *testing.T, dir string) { authortest.CaptureOff(t, dir, machines.Own(t), "relay", "cap") },
				"the capture shows the relay satellite, which the tree does not hold"},
			{"a capture of a state the tree does not declare", plainS1, func(t *testing.T, dir string) {
				off(t, dir)
				authortest.Tag(t, dir, "cap", "warm")
			}, refused + "/captures/1/states/0: a state that states.yaml does not declare"},
			{"a capture beside a tree that does not load", plainS1, func(t *testing.T, dir string) {
				edited(t, dir, "platforms/scaf/bundles/b1.yaml", "  bmc: L1\n", "  bmc: L9\n")
				off(t, dir)
			}, "the tree of the set does not load: tyto roost check says why"},
			{"a capture of its tree's model at the level of a set keyed by another image", relay, func(t *testing.T, dir string) {
				edited(t, dir, set, "version: L1", "version: L9")
				relayAs()(t, dir)
			}, "the tree holds a set at the capture's level keyed by another image: list the capture by hand"},
			{"a capture whose relay's level the key does not read", relay,
				relayAs(machines.Replace("machines/relay.yaml", "FirmwareVersion: SAT-L1}", "FirmwareVersion: 7}")),
				"the capture does not read as a set's entry: list it once its other gaps are closed"},
		} {
			t.Run(c.name+" is judged, with no value", func(t *testing.T) {
				fs := of(fragments(t, proposals(t, tree(t, c.first, c.add))), characterize.Untagged)
				if len(fs) != 1 || fs[0].YAML != "" || !slices.Equal(fs[0].Judgements, []string{c.why}) {
					t.Errorf("proposed %+v, want no value and the judgement %q", fs, c.why)
				}
			})
		}
		t.Run("a capture no set fits is proposed into none, and judged", func(t *testing.T) {
			const why = "no set that lists captures fits the capture's family and image: scaffold a tree from it, or " +
				"list it in a set by hand"
			for _, c := range []struct {
				name       string
				first, add func(t *testing.T, dir string)
			}{
				{"a capture of another family", plainS1, probedAs("", "relay", "cap")},
			} {
				t.Run(c.name, func(t *testing.T) {
					fs := of(fragments(t, proposals(t, tree(t, c.first, c.add))), characterize.Untagged)
					if len(fs) != 1 || fs[0].YAML != "" || !slices.Equal(fs[0].Judgements, []string{why}) {
						t.Errorf("proposed %+v, want no value and the judgement %q", fs, why)
					}
				})
			}
		})
	})
}

// A set that lists a machine and no capture, keyed by the image a capture shows, is the one gaps lists as unlinked; the
// capture is proposed into it as its primary, ahead of the machine, so that gaps, the proposal and compare all hold the
// tree to the capture once it is in.
func TestMachineSet(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-090", func(t *testing.T) {
		const set = "platforms/scaf/controllers/bmc/L1.yaml"
		dir := authortest.Roost(t, "relay", "cap")
		if _, err := scaffold(t.Context(),
			characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"}); err != nil {
			t.Fatalf("Scaffold = %v", err)
		}
		machineOnly(t, dir, set)
		fs := fragments(t, proposals(t, dir))
		untagged, unlinked := of(fs, characterize.Untagged), of(fs, characterize.Unlinked)
		const entries = "- sanitized: cap\n  levels:\n    satellite: L1\n- machine: mach\n  levels:\n    satellite: L1\n"
		primary := []string{"the set lists a machine and no capture: the capture is proposed as its primary, which " +
			"tyto roost compare holds the tree to in place of the machine; check the machine was made of it"}
		if len(untagged) != 1 || untagged[0].File != set || untagged[0].Mode != "replaces" || untagged[0].At != "/captures" ||
			untagged[0].YAML != entries || !slices.Equal(untagged[0].Judgements, primary) {
			t.Errorf("proposed %+v, want %q to replace the set's captures, with the judgement %q", untagged, entries, primary)
		}
		follow := []string{"the set lists a machine and no capture, so roost compare holds what it binds to the machine, " +
			"not to a capture: list the capture first in it, as the capture's untagged proposal says"}
		if len(unlinked) != 1 || unlinked[0].File != set || unlinked[0].YAML != "" ||
			!slices.Equal(unlinked[0].Judgements, follow) {
			t.Errorf("proposed %+v, want the set judged %q", unlinked, follow)
		}
		closes(t, dir, characterize.Untagged, characterize.Unlinked)
		if got := tree(t, dir).Sets["bmc"].Captures; len(got) != 2 || got[0].Sanitized != "cap" || got[1].Machine != "mach" {
			t.Errorf("the set lists %+v, want the capture first and the machine beside it", got)
		}
		var stdout, stderr bytes.Buffer
		if code := command.Main([]string{"roost", "compare", dir}, &stdout, &stderr); code != 0 ||
			stdout.String() != "scaf/bmc/L1: same\n" {
			t.Errorf("roost compare exited %d and printed %q, %q: want the set the same as its capture", code,
				stdout.String(), stderr.String())
		}
		modelled := func(t *testing.T) string {
			return machines.Crafted(t, machines.Replace("machines/plain.yaml", "      Name: System\n",
				"      Name: System\n      Model: S1\n"))
		}
		for _, c := range []struct {
			name, machine string
			first         func(t *testing.T) string
			capture       func(t *testing.T, dir string)
			why           string
		}{
			{"a capture of another model than the machine's is judged", "relay", func(*testing.T) string { return "" },
				func(t *testing.T, dir string) {
					authortest.Probed(t, dir, machines.Crafted(t, machines.Replace("machines/relay.yaml", "Model: SYN-SYS-1",
						"Model: SYN-SYS-2")), "relay", "cap")
				}, "the set's machine mach shows another system and chassis model than the capture's, or none, so the " +
					"capture is not taken as its primary: check which unit the machine was made of"},
			{"a capture beside a set neither is keyed by an image is judged", "plain", modelled,
				func(t *testing.T, dir string) { authortest.Probed(t, dir, modelled(t), "plain", "cap") },
				"neither the capture nor the set is keyed by an image, so nothing holds the capture to the machine but " +
					"its model: list it first in the set by hand where the machine was made of it"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := authortest.Empty(t)
				authortest.Probed(t, dir, c.first(t), c.machine, "first")
				_, err := scaffold(t.Context(),
					characterize.Request{Roost: dir, Capture: "first", Platform: "scaf", Machine: "mach"})
				if err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				machineOnly(t, dir, set)
				c.capture(t, dir)
				all := fragments(t, proposals(t, dir))
				fs := of(all, characterize.Untagged)
				if len(fs) != 1 || fs[0].YAML != "" || fs[0].Mode != "at" || !slices.Equal(fs[0].Judgements, []string{c.why}) {
					t.Errorf("proposed %+v, want no value and the judgement %q", fs, c.why)
				}
				// The set's own judgement says why the capture is not its primary, as the untagged proposal does.
				unlinked := []string{"the set lists a machine and no capture, so roost compare holds what it binds to the " +
					"machine, not to a capture: the capture is not proposed as its primary, as " + c.why}
				fs = of(all, characterize.Unlinked)
				if len(fs) != 1 || fs[0].File != set || !slices.Equal(fs[0].Judgements, unlinked) {
					t.Errorf("proposed %+v, want the set judged %q", fs, unlinked)
				}
			})
		}
		t.Run("a capture another tree takes is said to go there", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "first")
			if _, err := scaffold(t.Context(),
				characterize.Request{Roost: dir, Capture: "first", Platform: "scaf", Machine: "mach"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			machineOnly(t, dir, set)
			other := machines.Crafted(t, machines.Replace("machines/relay.yaml", "Model: SYN-SYS-1", "Model: SYN-SYS-2"))
			authortest.Probed(t, dir, other, "relay", "second")
			unit(t, dir, "second", "u1")
			_, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "second", Platform: "other"})
			if err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			authortest.Probed(t, dir, other, "relay", "cap")
			unit(t, dir, "cap", "u2")
			const there = "platforms/other/controllers/bmc/L1.yaml"
			all := fragments(t, proposals(t, dir))
			if fs := of(all, characterize.Untagged); len(fs) != 1 || fs[0].File != there || fs[0].YAML == "" {
				t.Fatalf("proposed %+v, want the capture listed in %s", fs, there)
			}
			want := []string{"the set lists a machine and no capture, so roost compare holds what it binds to the machine, " +
				"not to a capture: the capture's untagged proposal lists it in " + there + " instead"}
			if fs := of(all, characterize.Unlinked); len(fs) != 1 || fs[0].File != set || !slices.Equal(fs[0].Judgements, want) {
				t.Errorf("proposed %+v, want the set judged %q", fs, want)
			}
		})
	})
}

// unit records the unit a sanitized capture of the roost at dir is of, as tyto capture tag --unit does.
func unit(t *testing.T, dir, name, label string) {
	t.Helper()
	if err := capdir.SetTags(filepath.Join(dir, "captures/sanitized", name), nil, label, ""); err != nil {
		t.Fatal(err)
	}
}

// A capture's unit, as capture tag records it, is a condition its entry carries: a scaffold's and a proposal's alike, so
// that a capture of another unit beside one of the same conditions is placed.
func TestUnits(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-091", func(t *testing.T) {
		t.Run("a scaffold's entry carries the capture's unit", func(t *testing.T) {
			dir := authortest.Roost(t, "plain", "cap")
			unit(t, dir, "cap", "u1")
			if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			if got := tree(t, dir).Sets["bmc"].Captures; len(got) != 1 || got[0].Unit != "u1" {
				t.Errorf("the set lists %+v, want the capture of unit u1", got)
			}
		})
		t.Run("a capture of the conditions of one listed, but of another unit, is placed", func(t *testing.T) {
			dir := authortest.Empty(t)
			s1 := machines.Crafted(t, machines.Replace("machines/plain.yaml", "      Name: System\n",
				"      Name: System\n      Model: S1\n"))
			authortest.Probed(t, dir, s1, "plain", "first")
			if _, err := scaffold(t.Context(),
				characterize.Request{Roost: dir, Capture: "first", Platform: "scaf"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			authortest.Probed(t, dir, s1, "plain", "cap")
			unit(t, dir, "cap", "u2")
			fs := of(fragments(t, proposals(t, dir)), characterize.Untagged)
			if want := "- sanitized: cap\n  unit: u2\n"; len(fs) != 1 || fs[0].YAML != want || len(fs[0].Judgements) != 0 {
				t.Fatalf("proposed %+v, want %q", fs, want)
			}
			closes(t, dir, characterize.Untagged)
		})
	})
}

// relayGauge is the relay machine with a gauge the relay answers, a temperature of its board.
var relayGauge = machines.Replace("machines/relay.yaml", "    body: {Name: Board_0}\n  - path: /redfish/v1/Chassis/1/Sensors\n",
	`    body: {Name: Board_0, Sensors: {"@odata.id": /redfish/v1/Chassis/Board_0/Sensors}}
  - when: ["!early"]
    path: /redfish/v1/Chassis/Board_0/Sensors
    style: relay
    allow: GET
    collection: {type: SensorCollection, name: Sensors, members: [/redfish/v1/Chassis/Board_0/Sensors/Temp_0]}
  - when: ["!early"]
    path: /redfish/v1/Chassis/Board_0/Sensors/Temp_0
    style: relay
    allow: GET
    build: Sensor
    version: v1_14_0
    body: {Name: Temp_0, ReadingType: Temperature, Reading: 41.5, ReadingUnits: Cel,
      Chassis: {"@odata.id": /redfish/v1/Chassis/Board_0}}
  - path: /redfish/v1/Chassis/1/Sensors
`)

// quantities are the quantity gaps of the capture cap of the roost at dir, as "<file> <pointer>".
func quantities(t *testing.T, dir string) []string {
	t.Helper()
	all, err := find(characterize.Request{Roost: dir, Capture: "cap"})
	if err != nil {
		t.Fatalf("Find = %v", err)
	}
	var out []string
	for _, g := range all[0].Gaps {
		if g.Class == characterize.Quantity {
			out = append(out, g.File+" "+g.Pointer)
		}
	}
	return out
}

// A measure a relay answers is bound in the set of the relay's level, as the relay serves it: scaffold binds a relay's
// gauge there as it binds the BMC's in the BMC's, gaps names that set for one no row there binds, and the proposal writes
// its row there, in each tree that names the capture.
func TestRelayMeasures(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-098", func(t *testing.T) {
		const (
			relaySet = "platforms/scaf/controllers/satellite/L1.yaml"
			bmcSet   = "platforms/scaf/controllers/bmc/L1.yaml"
			temp     = "/redfish/v1/Chassis/Board_0/Sensors/Temp_0#/Reading"
			rx       = "/redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics#/RXBytes"
		)
		t.Run("scaffold binds a relay's gauge in the relay's set", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay", relayGauge)
			if !strings.Contains(string(readFile(t, dir, relaySet)), temp) ||
				strings.Contains(string(readFile(t, dir, bmcSet)), temp) {
				t.Errorf("the relay's set:\n%s\nthe BMC's:\n%s\nwant the gauge bound in the relay's alone",
					readFile(t, dir, relaySet), readFile(t, dir, bmcSet))
			}
			if got := quantities(t, dir); slices.ContainsFunc(got, func(g string) bool { return strings.HasSuffix(g, temp) }) {
				t.Errorf("gaps %v, want the gauge bound", got)
			}
			if code, said := check(t, dir); code != 0 {
				t.Errorf("roost check exited %d: %s", code, said)
			}
		})
		t.Run("a relay's measure a row of the BMC's set binds, as an older scaffold left it, is no gap", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay", relayGauge)
			moved := regexp.MustCompile(`(?m)^  - at: "` + regexp.QuoteMeta(temp) + `"\n    source: "[^"]*"\n`)
			row := moved.FindString(string(readFile(t, dir, relaySet)))
			if row == "" {
				t.Fatalf("the relay's set holds no row of the gauge to move:\n%s", readFile(t, dir, relaySet))
			}
			writeFile(t, dir, relaySet, moved.ReplaceAllString(string(readFile(t, dir, relaySet)), ""))
			writeFile(t, dir, bmcSet, string(readFile(t, dir, bmcSet))+row)
			if got := quantities(t, dir); slices.ContainsFunc(got, func(g string) bool { return strings.HasSuffix(g, temp) }) {
				t.Errorf("gaps %v, want the gauge bound where the tree binds it", got)
			}
			closes(t, dir, characterize.Quantity)
		})
		t.Run("a relay's counter is a gap of the relay's set, proposed there", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay")
			if got := quantities(t, dir); !slices.Contains(got, relaySet+" "+rx) {
				t.Errorf("gaps %v, want the counter a gap of the relay's set", got)
			}
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			if !slices.ContainsFunc(fs, func(f fragment) bool { return f.File == relaySet && strings.Contains(f.YAML, rx) }) {
				t.Errorf("proposals %+v, want the counter's row in the relay's set", fs)
			}
			closes(t, dir, characterize.Quantity)
		})
		t.Run("each tree that names the capture has its own gaps, proposed in it", func(t *testing.T) {
			dir := scaffoldProbed(t, "relay")
			if _, err := scaffold(t.Context(), characterize.Request{Roost: dir, Capture: "cap", Platform: "again"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			again := strings.Replace(relaySet, "/scaf/", "/again/", 1)
			if got := quantities(t, dir); !slices.Contains(got, relaySet+" "+rx) || !slices.Contains(got, again+" "+rx) {
				t.Errorf("gaps %v, want the counter a gap of each tree's relay set", got)
			}
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			for _, set := range []string{relaySet, again} {
				if !slices.ContainsFunc(fs, func(f fragment) bool { return f.File == set && strings.Contains(f.YAML, rx) }) {
					t.Errorf("proposals %+v, want the counter's row in %s", fs, set)
				}
			}
			// The one measure gets one signal name in every tree.
			signals := map[string][]string{}
			for _, f := range fs {
				if strings.HasSuffix(f.File, "/hardware.yaml") && strings.HasPrefix(f.At, "/signals/") {
					signals[f.File] = append(signals[f.File], f.At)
				}
			}
			scaf, other := signals["platforms/scaf/hardware.yaml"], signals["platforms/again/hardware.yaml"]
			if len(scaf) != 2 || !slices.Equal(scaf, other) {
				t.Errorf("signals %v, want the counters named alike in both trees", signals)
			}
		})
	})
}

// A tree file is held to a machine file's bounds, not to a hand-written file's: a capture of thousands of measures,
// scaffolded and its proposals applied, binds them all in one set that roost check reads. The rows tried at every
// resource would pass the tries a binding reads within, so each is tried at its own.
func TestLargeTree(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-100", func(t *testing.T) {
		dir := scaffoldProbed(t, "plain", authortest.Sensors(4100)...)
		closes(t, dir, characterize.Quantity)
		if size := len(readFile(t, dir, "platforms/scaf/controllers/bmc/L1.yaml")); size <= 384<<10 {
			t.Errorf("the set is %d bytes, no more than a hand-written file may be: the test proves nothing", size)
		}
	})
}

// A registry's version written as a schema's is proposed as a form, and the family takes it.
func TestSchemaVersioned(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-125", func(t *testing.T) {
		schema := machines.Replace("machines/plain.yaml", "{code: Base.1.4.0.,", "{code: Base.v1_4_0.,")
		fs := fragments(t, proposals(t, probed(t, "plain", schema)))
		if got := yamlOf(fs, characterize.ErrorForm, "/defaults/errors/code"); got != "value: Base.v1_4_0.\nfrom: capture\n" {
			t.Errorf("code proposed %q, want the prefix in the schema's form", got)
		}
		if got := yamlOf(fs, characterize.AnswerForm, "/defaults/sessions/unauthorized"); !strings.Contains(got,
			`\"code\":\"Base.v1_4_0.GeneralError\"`) {
			t.Errorf("the unauthorised answer proposed:\n%s\nwant its code kept", got)
		}
		closes(t, scaffoldProbed(t, "plain", schema), characterize.ErrorForm, characterize.AnswerForm)
	})
}

// named is what Propose prints of the class for the capture name of the roost at dir.
func named(t *testing.T, dir, name, class string) []fragment {
	t.Helper()
	all, err := propose(characterize.Request{Roost: dir, Capture: name})
	if err != nil {
		t.Fatalf("Propose = %v", err)
	}
	return of(fragments(t, all[0].Text()), class)
}

// The unauthorised answer is proposed over every capture of the family: the form most images show is the default, and
// each image that shows another is stated apart, whole.
func TestFamilyAnswer(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-127", func(t *testing.T) {
		const at = "/defaults/sessions/unauthorized"
		t.Run("the default is the form most images show, not most captures, and the other image is stated apart",
			func(t *testing.T) {
				dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"l2", "L2", ownHead},
					[3]string{"t1", "L3", twiceHead}, [3]string{"t2", "L3", twiceHead}, [3]string{"t3", "L3", twiceHead})
				fs := named(t, dir, "cap", characterize.AnswerForm)
				if got := yamlOf(fs, characterize.AnswerForm, at); got != "value:\n  status: 401\n  headers:\n"+
					"    - [Content-Length, \"0\"]\n    - [Date, \"\"]\nfrom: capture\n" {
					t.Errorf("default proposed %q, want the form two images show", got)
				}
				image := yamlOf(fs, characterize.AnswerForm, "/images")
				if !strings.Contains(image, "version: L3\n") || strings.Count(image, "[OData-Version, \"4.0\"]") != 2 ||
					!strings.Contains(image, "from: capture\n") || strings.Contains(image, "version: L2") {
					t.Errorf("image entry proposed %q, want the third image's answer whole, alone", image)
				}
				for _, name := range []string{"t2", "l2"} {
					other := named(t, dir, name, characterize.AnswerForm)
					if yamlOf(other, characterize.AnswerForm, at) != yamlOf(fs, characterize.AnswerForm, at) ||
						yamlOf(other, characterize.AnswerForm, "/images") != image {
						t.Errorf("proposed for %s %+v, want what is proposed for cap", name, other)
					}
				}
				all, err := propose(characterize.Request{Roost: dir})
				if err != nil || len(all) != 5 || all[0].Text() != proposals(t, dir) {
					t.Fatalf("Propose over every capture = %v, want cap's proposals first, as named alone", err)
				}
				for _, p := range all[1:] {
					if got := of(fragments(t, p.Text()), characterize.AnswerForm); slices.ContainsFunc(got,
						func(f fragment) bool { return f.YAML != "" }) {
						t.Errorf("%s proposed %+v again in the run", p.Capture, got)
					}
				}
				applied(t, dir, proposals(t, dir))
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d with the proposals in: %s", code, said)
				}
				left, err := find(characterize.Request{Roost: dir})
				if err != nil {
					t.Fatal(err)
				}
				for _, g := range left {
					if slices.ContainsFunc(g.Gaps, func(x characterize.Gap) bool {
						return x.Class == characterize.AnswerForm || x.Class == characterize.HeaderOrder
					}) {
						t.Errorf("%s: gaps %+v left with the proposals in", g.Capture, g.Gaps)
					}
				}
			})
		t.Run("of two images tied, the form that sends no header twice is the default", func(t *testing.T) {
			dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"t", "L3", twiceHead})
			fs := named(t, dir, "t", characterize.AnswerForm)
			if got := yamlOf(fs, characterize.AnswerForm, at); strings.Contains(got, "OData-Version") || got == "" {
				t.Errorf("default proposed %q, want the form that repeats no header", got)
			}
			if image := yamlOf(fs, characterize.AnswerForm, "/images"); !strings.Contains(image, "version: L3\n") {
				t.Errorf("image entry proposed %q, want the image that repeats one", image)
			}
		})
		t.Run("of two images tied otherwise, the default is judged and nothing proposed", func(t *testing.T) {
			dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"o", "L3", otherHead})
			fs := named(t, dir, "cap", characterize.AnswerForm)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
			if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
				!strings.HasPrefix(fs[i].Judgements[0], "2 forms of the answer are each shown by 1 images") ||
				yamlOf(fs, characterize.AnswerForm, "/images") != "" {
				t.Errorf("proposals %+v, want the default judged and no image proposed", fs)
			}
		})
		t.Run("captures of one image that differ are judged, and that image is left to the default", func(t *testing.T) {
			dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"x", "L1", twiceHead},
				[3]string{"l2", "L2", ownHead})
			fs := named(t, dir, "cap", characterize.AnswerForm)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
			if i < 0 || fs[i].YAML == "" || !slices.ContainsFunc(fs[i].Judgements, func(j string) bool {
				return strings.HasPrefix(j, "the captures of 1 images show more than one form each")
			}) || yamlOf(fs, characterize.AnswerForm, "/images") != "" {
				t.Errorf("proposals %+v, want the default of the other image, the image that differs judged", fs)
			}
		})
		t.Run("captures that differ under a family whose key reads no image are judged: the key comes first",
			func(t *testing.T) {
				dir := probed(t, "plain")
				authortest.Probed(t, dir, machines.Crafted(t, machines.Replace("machines/plain.yaml",
					`[Content-Length, "${length}"], [OData-Version, "4.0"], [Date, "${date}"]]`+"\n  empty:",
					`[Content-Length, "${length}"], [Date, "${date}"]]`+"\n  empty:")), "plain", "o")
				fs := of(fragments(t, proposals(t, dir)), characterize.AnswerForm)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
				if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
					!strings.HasSuffix(fs[i].Judgements[0], "propose the image key first") {
					t.Errorf("proposals %+v, want the answer judged until the key reads the image", fs)
				}
			})
		t.Run("headers stated in another order are proposed in the order most images show, the other image apart",
			func(t *testing.T) {
				dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"l2", "L2", ownHead},
					[3]string{"t", "L3", twiceHead})
				edited(t, dir, "families/levels.yaml", "defaults:\n", "defaults:\n  sessions:\n    unauthorized: "+
					"{value: {status: 401, headers: [[Date, lab], [Content-Length, \"0\"]]}, from: manual}\n")
				for _, name := range []string{"cap", "t"} {
					fs := named(t, dir, name, characterize.HeaderOrder)
					if got := yamlOf(fs, characterize.HeaderOrder, at+"/value/headers"); got !=
						"- [Content-Length, \"0\"]\n- [Date, lab]\n" {
						t.Errorf("%s: default headers proposed %q, want the order two images show, as stated", name, got)
					}
					image := yamlOf(fs, characterize.HeaderOrder, "/images")
					if !strings.Contains(image, "version: L3\n") || !strings.Contains(image, "- [Content-Length, \"0\"]\n"+
						"            - [OData-Version, \"4.0\"]\n            - [OData-Version, \"4.0\"]\n"+
						"            - [Date, lab]\n") || !strings.HasSuffix(image, "from: manual\n") {
						t.Errorf("%s: image entry proposed %q, want the stated answer in the third image's order", name, image)
					}
				}
			})
		t.Run("captures of one order that differ in a header the family does not state leave it blank, whichever is named",
			func(t *testing.T) {
				dir := answeringAll(t,
					[3]string{"cap", "L1", `[Content-Length, "${length}"], [Cache-Control, no-cache], [Date, "${date}"]`},
					[3]string{"c2", "L2", `[Content-Length, "${length}"], [Cache-Control, no-store], [Date, "${date}"]`})
				edited(t, dir, "families/levels.yaml", "defaults:\n", "defaults:\n  sessions:\n    unauthorized: "+
					"{value: {status: 401, headers: [[Date, lab], [Content-Length, \"0\"]]}, from: manual}\n")
				for _, name := range []string{"cap", "c2"} {
					fs := named(t, dir, name, characterize.HeaderOrder)
					i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at+"/value/headers" })
					if i < 0 || fs[i].YAML != "- [Content-Length, \"0\"]\n- [Cache-Control, \"\"]\n- [Date, lab]\n" ||
						!slices.Contains(fs[i].Judgements, "Cache-Control differs over the 2 captures that show the form, "+
							"in 2 values, so none of them is proposed") {
						t.Errorf("%s: proposals %+v, want the header they differ in blank, and judged", name, fs)
					}
				}
			})
		t.Run("a provisional answer is replaced by the form most images show, the other image apart, and closes every gap",
			func(t *testing.T) {
				dir := answeringAll(t, [3]string{"cap", "L1", ownHead}, [3]string{"l2", "L2", ownHead},
					[3]string{"t", "L3", twiceHead})
				edited(t, dir, "families/levels.yaml", "defaults:\n", "defaults:\n  sessions:\n    unauthorized: "+
					"{value: {status: 401, headers: [[Content-Length, \"0\"], [Date, lab]]}, from: provisional}\n")
				fs := named(t, dir, "cap", characterize.AnswerForm)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
				if i < 0 || fs[i].Mode != "replaces" || fs[i].YAML != "value:\n  status: 401\n  headers:\n"+
					"    - [Content-Length, \"0\"]\n    - [Date, lab]\nfrom: capture\n" ||
					!strings.Contains(yamlOf(fs, characterize.AnswerForm, "/images"), "version: L3\n") {
					t.Fatalf("proposals %+v, want the default replaced, its date kept, and the third image apart", fs)
				}
				for _, name := range []string{"l2", "t"} {
					got := named(t, dir, name, characterize.AnswerForm)
					if yamlOf(got, characterize.AnswerForm, at) != fs[i].YAML ||
						yamlOf(got, characterize.AnswerForm, "/images") != yamlOf(fs, characterize.AnswerForm, "/images") {
						t.Errorf("proposed for %s %+v, want what is proposed for cap", name, got)
					}
				}
				applied(t, dir, proposals(t, dir))
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d with the proposals in: %s", code, said)
				}
				left, err := find(characterize.Request{Roost: dir})
				if err != nil {
					t.Fatal(err)
				}
				for _, g := range left {
					if slices.ContainsFunc(g.Gaps, func(x characterize.Gap) bool {
						return x.Class == characterize.AnswerForm || x.Class == characterize.HeaderOrder
					}) {
						t.Errorf("%s: gaps %+v left with the proposals in", g.Capture, g.Gaps)
					}
				}
			})
	})
}

// A page size is read off the next links of every capture of the family, and is the captures' where one of them shows a
// full page, else the characteriser's to own.
func TestFamilyPages(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-133", func(t *testing.T) {
		const at = "/defaults/queries/perPage/ComputerSystemCollection"
		// beside is the roost at dir with the capture other of the plain machine made with the changes.
		beside := func(t *testing.T, dir string, changes ...machines.Change) string {
			authortest.Probed(t, dir, machines.Crafted(t, changes...), "plain", "other")
			return dir
		}
		stated := func(t *testing.T, dir, value string) string {
			return stating(t, dir, "  queries:\n    perPage: {ComputerSystemCollection: "+value+"}\n")
		}
		// one is the page size proposed for the capture name, alone.
		one := func(t *testing.T, dir, name string) fragment {
			t.Helper()
			fs := named(t, dir, name, characterize.PageSize)
			if len(fs) != 1 {
				t.Fatalf("%s: proposals %+v, want one page size", name, fs)
			}
			return fs[0]
		}
		t.Run("pages seen with no members are proposed the step of their links, as yours to own", func(t *testing.T) {
			dir := scaffoldProbed(t, "plain", paged, unfilled, stepping("$skip=50"))
			f := one(t, dir, "cap")
			if f.At != at || f.YAML != "value: 50\nfrom: manual\n" || len(f.Judgements) != 1 ||
				!strings.Contains(f.Judgements[0], "no page is seen full") {
				t.Errorf("proposal %+v, want the links' step, from manual, judged", f)
			}
			closes(t, dir, characterize.PageSize)
		})
		t.Run("a full page of any capture of the family makes the step the captures', whichever is named", func(t *testing.T) {
			dir := beside(t, probed(t, "plain", paged, unfilled), paged)
			for _, name := range []string{"cap", "other"} {
				if f := one(t, dir, name); f.YAML != "value: 1\nfrom: capture\n" {
					t.Errorf("%s: proposal %+v, want the size from the capture", name, f)
				}
			}
		})
		t.Run("a guess is proposed again by what shows it: a full page, or the step alone", func(t *testing.T) {
			for _, c := range []struct {
				name, value, mode, at, yaml string
				changes                     []machines.Change
			}{
				{"shown by a full page", "{value: 1, from: provisional}", "replaces", at + "/from", "capture\n", nil},
				{"shown by the step alone", "{value: 1, from: emulated}", "replaces", at + "/from", "manual\n",
					[]machines.Change{unfilled}},
				{"not shown", "{value: 2, from: provisional}", "replaces", at, "value: 1\nfrom: capture\n", nil},
			} {
				dir := stated(t, probed(t, "plain", append([]machines.Change{paged}, c.changes...)...), c.value)
				if f := one(t, dir, "cap"); f.Mode != c.mode || f.At != c.at || f.YAML != c.yaml {
					t.Errorf("%s: proposal %+v, want %q at %s", c.name, f, c.yaml, c.at)
				}
			}
		})
		t.Run("a capture that cannot be read is left out, and counted", func(t *testing.T) {
			dir := beside(t, probed(t, "plain", paged), paged, stepping("$skip=50"))
			if err := os.Remove(filepath.Join(dir, "captures/sanitized/other.sanitize-report.json")); err != nil {
				t.Fatal(err)
			}
			if f := one(t, dir, "cap"); f.YAML != "value: 1\nfrom: capture\n" || len(f.Judgements) != 1 ||
				!strings.HasPrefix(f.Judgements[0], "1 captures of the roost do not verify alone") {
				t.Errorf("proposal %+v, want the size of the capture that reads, the other counted", f)
			}
		})
		t.Run("a capture whose image states a size of its own is not read for the default's", func(t *testing.T) {
			pages := func(step, version string) []machines.Change {
				return []machines.Change{machines.Replace("machines/levels.yaml",
					"collection: {type: ComputerSystemCollection, name: Systems, members: [/redfish/v1/Systems/Self]}",
					`body: {"@odata.type": "#ComputerSystemCollection.ComputerSystemCollection", Name: Systems, `+
						`Members: [{"@odata.id": /redfish/v1/Systems/Self}], `+
						`"Members@odata.nextLink": "/redfish/v1/Systems?$skip=`+step+`"}`),
					machines.Replace("machines/levels.yaml", "Version: IMG-ALPHA-STD-L1.bin", "Version: IMG-ALPHA-STD-"+
						version+".bin")}
			}
			dir := probed(t, "levels", pages("1", "L3")...)
			authortest.Probed(t, dir, machines.Crafted(t, pages("50", "L1")...), "levels", "own")
			edited(t, dir, "families/levels.yaml", "    profile:\n      errors:\n", "    profile:\n      queries:\n"+
				"        perPage: {ComputerSystemCollection: {value: 50, from: manual}}\n      errors:\n")
			if f := one(t, dir, "cap"); f.YAML != "value: 1\nfrom: capture\n" {
				t.Errorf("proposal %+v, want the size the other image's captures show", f)
			}
		})
		t.Run("captures whose links step differently are judged with each step, and proposed none", func(t *testing.T) {
			dir := beside(t, probed(t, "plain", paged), paged, unfilled, stepping("$skip=50"))
			for _, name := range []string{"cap", "other"} {
				if f := one(t, dir, name); f.YAML != "" || len(f.Judgements) != 1 ||
					!strings.Contains(f.Judgements[0], "by 1 in 1, 50 in 1") {
					t.Errorf("%s: proposal %+v, want both steps judged", name, f)
				}
			}
		})
	})
}

// The image key is read off one member every capture of the family names its image by: an inventory member whose id and
// text keep to a version, else the BMC's one manager. Each set is keyed by the version the rule cuts.
func TestFamilyImageKey(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-134", func(t *testing.T) {
		const bios = "{Name: BIOS, Version: B2}"
		firmware := func(version string) string { return "{Name: BMC Firmware, Version: " + version + ", " + related + "}" }
		// beside scaffolds the capture two of the plain machine made with the changes into a tree of its own.
		beside := func(t *testing.T, dir string, changes ...machines.Change) string {
			authortest.Probed(t, dir, machines.Crafted(t, changes...), "plain", "two")
			if _, err := scaffold(t.Context(),
				characterize.Request{Roost: dir, Capture: "two", Platform: "second"}); err != nil {
				t.Fatalf("Scaffold = %v", err)
			}
			return dir
		}
		const set, second = "platforms/scaf/controllers/bmc/L1.yaml", "platforms/second/controllers/bmc/L1.yaml"
		keyOf := func(fs []fragment, file string) string {
			return yamlOf(slices.DeleteFunc(slices.Clone(fs), func(f fragment) bool { return f.File != file }),
				characterize.ImageKey, "/key")
		}
		// allIn applies what is proposed over every capture, and holds that roost check takes the roost and no gap of the
		// key is left.
		allIn := func(t *testing.T, dir string) {
			t.Helper()
			all, err := propose(characterize.Request{Roost: dir})
			if err != nil {
				t.Fatalf("Propose = %v", err)
			}
			for _, p := range all {
				applied(t, dir, p.Text())
			}
			if code, said := check(t, dir); code != 0 {
				t.Fatalf("roost check exited %d with the proposals in: %s", code, said)
			}
			left, err := find(characterize.Request{Roost: dir})
			if err != nil {
				t.Fatal(err)
			}
			for _, g := range left {
				if slices.ContainsFunc(g.Gaps, func(x characterize.Gap) bool {
					return x.Class == characterize.ImageKey || x.Class == characterize.Unkeyed
				}) {
					t.Errorf("%s: gaps %+v left", g.Capture, g.Gaps)
				}
			}
		}
		t.Run("a member whose id holds its version leaves the key to the BMC's manager", func(t *testing.T) {
			dir := scaffoldProbed(t, "plain", append(inventoriedAs("BMC-4.1.2", firmware("4.1.2"), bios), managed("4.1.2"))...)
			fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/key/image" })
			if i < 0 || !strings.HasPrefix(fs[i].YAML, "role: manager\npointer: \"/FirmwareVersion\"\npattern: ") ||
				!slices.ContainsFunc(fs[i].Judgements, func(j string) bool {
					return strings.Contains(j, "1 hold its version in their id")
				}) {
				t.Errorf("proposals %+v, want the key on the manager's version, judged for why", fs)
			}
			if got := keyOf(fs, set); got != "image:\n  version: \"4.1.2\"\n" {
				t.Errorf("set key %q, want the version cut from the manager's", got)
			}
			closes(t, dir, characterize.ImageKey, characterize.Unkeyed)
		})
		t.Run("a member nothing shows is the BMC's leaves the key to the manager, so two images of it stay two",
			func(t *testing.T) {
				imaged := func(version string) []machines.Change {
					return append(inventoriedAs("BMC-"+version, "{Name: BMC Firmware, Version: "+version+", "+
						`RelatedItem: [{"@odata.id": /redfish/v1/UpdateService/FirmwareInventory/BIOS}]}`,
						"{Name: BIOS, Version: 2.0.1}"), managed(version))
				}
				dir := beside(t, scaffoldProbed(t, "plain", imaged("4.1.2")...), imaged("4.2.0")...)
				allIn(t, dir)
				for file, version := range map[string]string{set: "4.1.2", second: "4.2.0"} {
					if got := string(readFile(t, dir, file)); !strings.Contains(got, "version: \""+version+"\"") &&
						!strings.Contains(got, "version: "+version) {
						t.Errorf("%s is not keyed by its BMC's version %s:\n%s", file, version, got)
					}
				}
			})
		t.Run("the proposals of one capture key every set that lists a capture of the family, and no other's",
			func(t *testing.T) {
				dir := beside(t, scaffoldProbed(t, "plain", inventoried(firmware("4.1.2"), bios)...),
					inventoried(firmware("4.2.0"), bios)...)
				authortest.Probed(t, dir, "", "levels", "other")
				if _, err := scaffold(t.Context(),
					characterize.Request{Roost: dir, Capture: "other", Platform: "third"}); err != nil {
					t.Fatalf("Scaffold = %v", err)
				}
				text := proposals(t, dir)
				if strings.Contains(text, "platforms/third/") {
					t.Errorf("a set of another family is proposed for:\n%s", text)
				}
				applied(t, dir, text)
				if code, said := check(t, dir); code != 0 {
					t.Fatalf("roost check exited %d with one capture's proposals in: %s", code, said)
				}
				fs := slices.Concat(named(t, dir, "two", characterize.ImageKey), named(t, dir, "two", characterize.Unkeyed))
				if len(fs) != 0 {
					t.Errorf("the other capture is left %+v", fs)
				}
			})
		t.Run("a run over every capture keys each set once, and says once what is judged of it", func(t *testing.T) {
			dir := beside(t, scaffoldProbed(t, "plain", inventoried(firmware("4.1.2"), bios)...),
				inventoried(firmware("4.2.0"), bios)...)
			all, err := propose(characterize.Request{Roost: dir})
			if err != nil {
				t.Fatalf("Propose = %v", err)
			}
			seen := map[string]int{}
			for _, p := range all {
				for _, f := range of(fragments(t, p.Text()), characterize.ImageKey) {
					seen[f.File+" "+strconv.FormatBool(f.YAML != "")]++
				}
			}
			if seen[set+" true"] != 1 || seen[second+" true"] != 1 || seen[set+" false"] != 0 || seen[second+" false"] != 1 {
				t.Errorf("fragments by file and whether they hold a value: %v, want each set keyed once, and the second "+
					"capture told of its own alone", seen)
			}
		})
		t.Run("a member that gives no dotted version leaves the key to the BMC's manager", func(t *testing.T) {
			dir := probed(t, "plain", append(inventoried(firmware("IMG-L4"), bios), managed("4.1.2"))...)
			fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
			if got := yamlOf(fs, characterize.ImageKey, "/key/image"); !strings.HasPrefix(got, "role: manager\n") {
				t.Errorf("proposals %+v, want the key on the manager's version", fs)
			}
		})
		t.Run("the pattern is fitted to the names every capture gives, and each set keyed by its own capture's",
			func(t *testing.T) {
				dir := beside(t, scaffoldProbed(t, "plain", inventoried(firmware("BMC v4.1.2 rel"), bios)...),
					inventoried(firmware("BMC v4.2.0 rel"), bios)...)
				want := yamlOf(named(t, dir, "cap", characterize.ImageKey), characterize.ImageKey, "/key/image")
				if !strings.HasPrefix(want, "role: image\npointer: \"/Version\"\npattern: ") {
					t.Fatalf("key proposed %q, want it on the inventory member", want)
				}
				for name, key := range map[string][2]string{"cap": {set, "4.1.2"}, "two": {second, "4.2.0"}} {
					fs := named(t, dir, name, characterize.ImageKey)
					if got := yamlOf(fs, characterize.ImageKey, "/key/image"); got != want {
						t.Errorf("%s: key proposed %q, want %q as for cap", name, got, want)
					}
					if got := keyOf(fs, key[0]); got != "image:\n  version: \""+key[1]+"\"\n" {
						t.Errorf("%s: set key %q, want version %s", name, got, key[1])
					}
				}
				allIn(t, dir)
			})
		t.Run("no more of the image's name is printed than the version the rule cuts", func(t *testing.T) {
			dir := scaffoldProbed(t, "plain", inventoried(firmware("\"4.1.2 "+markers[0]+"\""), bios)...)
			held := false
			if err := filepath.WalkDir(filepath.Join(dir, "captures/sanitized/cap"),
				func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					data, err := os.ReadFile(p)
					held = held || bytes.Contains(data, []byte("4.1.2 "+markers[0]))
					return err
				}); err != nil || !held {
				t.Fatalf("the capture holds no marked name: %v, so the test shows nothing", err)
			}
			text := proposals(t, dir)
			if got := keyOf(fragments(t, text), set); got != "image:\n  version: \"4.1.2\"\n" ||
				strings.Contains(text, markers[0]) {
				t.Errorf("set key %q, the marker printed %v; want the version alone", got, strings.Contains(text, markers[0]))
			}
		})
		t.Run("a member one capture of the family lacks is passed over for one they all give", func(t *testing.T) {
			dir := beside(t, scaffoldProbed(t, "plain", append(inventoriedAs("BMC", firmware("9.9.1"), bios),
				managed("4.1.2"))...), append(inventoriedAs("Second", firmware("9.9.1"), bios), managed("4.2.0"))...)
			for _, name := range []string{"cap", "two"} {
				fs := named(t, dir, name, characterize.ImageKey)
				if got := yamlOf(fs, characterize.ImageKey, "/key/image"); !strings.HasPrefix(got, "role: manager\n") {
					t.Errorf("%s: proposals %+v, want the key on the manager's version", name, fs)
				}
			}
			allIn(t, dir)
		})
		t.Run("a key's model and board are read only where every capture of the family gives them at one path",
			func(t *testing.T) {
				dir := scaffoldProbed(t, "plain", inventoried(firmware("4.1.2"), bios)...)
				other := inventoried(firmware("4.2.0"), bios)
				beside(t, dir, other[:len(other)-1]...)
				for _, name := range []string{"cap", "two"} {
					fs := named(t, dir, name, characterize.ImageKey)
					if i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/key/image" }); i < 0 ||
						fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
						!strings.Contains(fs[i].Judgements[0], "no one system and chassis model") {
						t.Errorf("%s: proposals %+v, want the key judged for the model one capture lacks", name, fs)
					}
				}
			})
		t.Run("an inventory member is read where it alone has the manager's version, else the manager", func(t *testing.T) {
			for version, want := range map[string]string{"4.1.2 rel": "/FirmwareVersion", "B2": "/Version"} {
				dir := probed(t, "plain", append(inventoried("{Name: BMC Firmware, Version: 4.1.2, "+
					`RelatedItem: [{"@odata.id": /redfish/v1/UpdateService/FirmwareInventory/BIOS}]}`,
					"{Name: BIOS, Version: "+version+"}"), managed("4.1.2"))...)
				fs := of(fragments(t, proposals(t, dir)), characterize.ImageKey)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/key/image" })
				if i < 0 || !strings.Contains(fs[i].YAML, `pointer: "`+want+`"`) {
					t.Errorf("BIOS at %s: proposals %+v, want the key on %s", version, fs, want)
				}
			}
		})
		t.Run("a set whose captures run images of two versions is judged, and its key left to write", func(t *testing.T) {
			dir := scaffoldProbed(t, "plain", inventoried(firmware("4.1.2"), bios)...)
			authortest.Probed(t, dir, machines.Crafted(t, inventoried(firmware("4.2.0"), bios)...), "plain", "two")
			edited(t, dir, set, "captures:\n", "captures:\n  - sanitized: two\n")
			for _, name := range []string{"cap", "two"} {
				fs := named(t, dir, name, characterize.ImageKey)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.File == set })
				if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
					!strings.Contains(fs[i].Judgements[0], "2 versions") {
					t.Errorf("%s: proposals %+v, want the set's key judged for its two images", name, fs)
				}
			}
		})
	})
}

// A reading the capture writes in exponent form is a signal at its plain decimal where serve writes that back as the
// capture has it, else a signal fixed as the capture has it, by scaffold and proposal alike; any other is left to the
// characteriser, each shape in its own words.
func TestExponentReadings(t *testing.T) {
	t.Parallel()
	const at, id = "/redfish/v1/Chassis/1/Sensors/Inlet#/Reading", "chassis.chassis-1-sensors-inlet-reading"
	const set, hardware = "platforms/scaf/controllers/bmc/L1.yaml", "platforms/scaf/hardware.yaml"
	reading := func(lit string) machines.Change {
		return machines.Replace("machines/relay.yaml", "Reading: 24.5, ReadingUnits", "Reading: "+lit+", ReadingUnits")
	}
	// captured scaffolds the relay machine whose inlet the capture holds as lit, byte for byte.
	captured := func(t *testing.T, lit string) string {
		t.Helper()
		dir := scaffoldProbed(t, "relay", reading(lit))
		held := false
		files, err := filepath.Glob(filepath.Join(dir, "captures/sanitized/cap/bodies/*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			held = held || regexp.MustCompile(`"Reading": ?`+regexp.QuoteMeta(lit)+`[,}]`).Match(data)
		}
		if !held {
			t.Fatalf("the capture does not hold the reading as %s", lit)
		}
		return dir
	}
	// holds checks that the scaffold of the capture at lit holds it in a signal from from, and a proposal gives that signal.
	holds := func(t *testing.T, lit, from string) {
		t.Run("a scaffold holds the reading in a signal, and serve answers it as captured", func(t *testing.T) {
			dir := captured(t, lit)
			if hw := string(readFile(t, dir, hardware)); !strings.Contains(hw, "  "+id+":\n    from: \""+from+"\"\n") {
				t.Fatalf("the scaffold holds no signal from %s:\n%s", from, hw)
			}
			addr, _ := serveAs(t, dir, "scaf")
			client := &http.Client{Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // a test node
			defer client.CloseIdleConnections()
			req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/redfish/v1/Chassis/1/Sensors/Inlet", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth("admin", "admin-pw-1")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || !regexp.MustCompile(`"Reading": ?`+regexp.QuoteMeta(lit)+`[,}]`).Match(body) {
				t.Errorf("GET of the inlet answered %d %s, %v; want the reading as captured", resp.StatusCode, body, err)
			}
			if code, said := check(t, dir); code != 0 {
				t.Errorf("roost check exited %d: %s", code, said)
			}
			var stdout, stderr bytes.Buffer
			if code := command.Main([]string{"roost", "compare", dir}, &stdout, &stderr); code != 0 ||
				stdout.String() != "scaf/bmc/L1: same\n" {
				t.Errorf("roost compare exited %d and printed %q, %q: want the set the same as its capture", code,
					stdout.String(), stderr.String())
			}
		})
		t.Run("a proposal gives the signal the scaffold does, and closes the gap", func(t *testing.T) {
			dir := captured(t, lit)
			for file, cut := range map[string]string{
				set:      "  - at: \"" + at + "\"\n    source: \"q:" + id + "\"\n",
				hardware: "  " + id + ":\n    from: \"" + from + "\"\n    kind: temperature\n",
			} {
				was := string(readFile(t, dir, file))
				if !strings.Contains(was, cut) {
					t.Fatalf("%s does not hold %q", file, cut)
				}
				writeFile(t, dir, file, strings.Replace(was, cut, "", 1))
			}
			fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
			if got := yamlOf(fs, characterize.Quantity, "/signals/"+id); got != "from: \""+from+"\"\nkind: temperature\n" {
				t.Errorf("signal %q, want one from %s", got, from)
			}
			closes(t, dir, characterize.Quantity)
		})
	}
	t.Run("T-ROOST-143", func(t *testing.T) {
		holds(t, "1.50e-254", "1.50e-254")
		t.Run("a check says why it refuses a definition, and does not quote it", func(t *testing.T) {
			const plain = ": /signals/chassis.read/from: "
			const rule = "a number in exponent form is a whole definition"
			for from, exponent := range map[string]bool{"sum(" + id + ", 1)": true, "sum(1,": false} {
				dir := captured(t, "1.50e-254")
				edited(t, dir, hardware, "signals:\n", "signals:\n  chassis.read:\n    from: \""+from+"\"\n")
				if code, said := check(t, dir); code == 0 || strings.Contains(said, "sum(") || !strings.Contains(said, plain) ||
					strings.Contains(said, rule) != exponent {
					t.Errorf("%s: roost check exited %d: %s; want what is wrong with it, unquoted", from, code, said)
				}
			}
		})
	})
	t.Run("T-ROOST-137", func(t *testing.T) {
		holds(t, "2.450e+01", "24.5")
		t.Run("a reading no signal gives back is bound by neither, and judged by its shape", func(t *testing.T) {
			said := map[string]string{}
			for _, lit := range []string{"12.5e-09", "24.1234567"} {
				dir := captured(t, lit)
				if hw := string(readFile(t, dir, hardware)); strings.Contains(hw, id+":") {
					t.Errorf("%s: the scaffold holds a signal for it:\n%s", lit, hw)
				}
				fs := of(fragments(t, proposals(t, dir)), characterize.Quantity)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == "/signals/"+id })
				if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 || strings.Contains(fs[i].Judgements[0], lit) ||
					said[fs[i].Judgements[0]] != "" {
					t.Errorf("%s: proposals %+v, want the signal judged in words of its own", lit, fs)
					continue
				}
				said[fs[i].Judgements[0]] = lit
			}
		})
	})
}

// unstated is the levels family of the roost at dir with no default for its not-found answer and its tags.
func unstated(t *testing.T, dir string) string {
	t.Helper()
	edited(t, dir, "families/levels.yaml", "  bodies:\n    etag: {value: {digits: 16}, from: manual}\n", "")
	edited(t, dir, "families/levels.yaml", "    notFound: {value: page, from: manual}\n", "")
	return dir
}

// levelled adds to the roost at dir the capture name of the levels machine made with the changes, at the version given.
func levelled(t *testing.T, dir, name, version string, changes ...machines.Change) {
	t.Helper()
	if version != "L1" {
		changes = append(changes, machines.Replace("machines/levels.yaml", "Version: IMG-ALPHA-STD-L1.bin",
			"Version: IMG-ALPHA-STD-"+version+".bin"))
	}
	authortest.Probed(t, dir, machines.Crafted(t, changes...), "levels", name)
}

// missingPage makes the levels machine answer a path it lacks with a page, and tags12 tag its bodies with 12 digits.
var (
	missingPage = machines.Replace("machines/levels.yaml", "answers:\n  missing: [{under: \"\", form: empty}]\n",
		"  page:\n    contentType: text/html\n    headers: [[Content-Type, \"${type}\"], [Content-Length, \"${length}\"], "+
			"[Date, \"${date}\"]]\n    body: \"<html>none</html>\\n\"\nanswers:\n  missing: [{under: \"\", form: page}]\n")
	tags12 = machines.Replace("machines/levels.yaml", "etag: {digits: 16, quoted: true}",
		"etag: {digits: 12, upper: true, quoted: true}")
)

// closesIn applies what is proposed over every capture of the roost at dir, as often as it takes and no more than rounds,
// each time to a roost that checks, until no gap of the classes is left.
func closesIn(t *testing.T, dir string, rounds int, classes ...string) {
	t.Helper()
	for range rounds {
		all, err := propose(characterize.Request{Roost: dir})
		if err != nil {
			t.Fatalf("Propose = %v", err)
		}
		for _, p := range all {
			applied(t, dir, p.Text())
		}
		if code, said := check(t, dir); code != 0 {
			t.Fatalf("roost check exited %d with the proposals in: %s", code, said)
		}
	}
	left, err := find(characterize.Request{Roost: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range left {
		if slices.ContainsFunc(g.Gaps, func(x characterize.Gap) bool { return slices.Contains(classes, x.Class) }) {
			t.Errorf("%s: gaps %+v left after %d rounds of proposals", g.Capture, g.Gaps, rounds)
		}
	}
}

// The not-found answer is proposed over every capture of the family, as the unauthorised one is: the form and head most
// images show at the default, and each image that shows another apart.
func TestFamilyNotFound(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-139", func(t *testing.T) {
		const at, heads = "/defaults/errors/notFound", "/defaults/errors/heads/"
		const emptyHead = "value:\n  - [Content-Length, \"0\"]\n  - [Date, \"\"]\nfrom: capture\n"
		t.Run("the form most images show is the default, and the other image apart, with its head, whichever is named",
			func(t *testing.T) {
				dir := authortest.Empty(t)
				levelled(t, dir, "cap", "L1")
				levelled(t, dir, "l3", "L3")
				for _, name := range []string{"p1", "p2", "p3"} {
					levelled(t, dir, name, "L4", missingPage)
				}
				unstated(t, dir)
				for _, name := range []string{"cap", "p1"} {
					fs := named(t, dir, name, characterize.AnswerForm)
					if got := yamlOf(fs, characterize.AnswerForm, at); got != "value: empty\nfrom: capture\n" {
						t.Errorf("%s: default proposed %q, want the form two images show", name, got)
					}
					if got := yamlOf(fs, characterize.AnswerForm, heads+"empty"); got != emptyHead {
						t.Errorf("%s: default head proposed %q, want %q", name, got, emptyHead)
					}
					if got := yamlOf(fs, characterize.AnswerForm, "/images"); got != "- line: ALPHA\n  channel: STD\n"+
						"  version: L4\n"+
						"  profile:\n    errors:\n      notFound:\n        value: page\n        from: capture\n      heads:\n"+
						"        page:\n          value:\n            - [Content-Type, text/html]\n"+
						"            - [Content-Length, \"0\"]\n            - [Date, \"\"]\n          from: capture\n" {
						t.Errorf("%s: image entry proposed %q, want the fourth image's form and head", name, got)
					}
				}
				all, err := propose(characterize.Request{Roost: dir})
				if err != nil {
					t.Fatal(err)
				}
				entries := 0
				for _, p := range all {
					for _, f := range of(fragments(t, p.Text()), characterize.AnswerForm) {
						if f.At == "/images" && f.YAML != "" {
							entries++
						}
						if f.YAML == "" && (len(f.Judgements) == 0 || !strings.HasPrefix(f.Judgements[len(f.Judgements)-1],
							"another capture of the run proposes it") && f.At != "/defaults/sessions/unauthorized") {
							t.Errorf("%s: proposal %+v, want it judged as another capture's", p.Capture, f)
						}
					}
				}
				if entries != 1 {
					t.Errorf("a run over every capture proposes %d entries of the image, want 1", entries)
				}
				closesIn(t, dir, 1, characterize.AnswerForm)
			})
		t.Run("an image the family has an entry for is stated in it, place by place", func(t *testing.T) {
			dir := authortest.Empty(t)
			levelled(t, dir, "cap", "L1", missingPage)
			levelled(t, dir, "l3", "L3")
			levelled(t, dir, "l4", "L4")
			fs := named(t, unstated(t, dir), "cap", characterize.AnswerForm)
			for place, want := range map[string]string{at: "value: empty\n", heads + "empty": emptyHead,
				"/images/0/profile/errors/notFound":   "value: page\n",
				"/images/0/profile/errors/heads/page": "value:\n  - [Content-Type, text/html]\n", "/images": ""} {
				if got := yamlOf(fs, characterize.AnswerForm, place); !strings.HasPrefix(got, want) || want == "" && got != "" {
					t.Errorf("at %s proposed %q, want %q", place, got, want)
				}
			}
			for _, f := range fs {
				if strings.HasPrefix(f.At, "/images/") && (len(f.Judgements) == 1) != strings.HasSuffix(f.At, "/heads/page") {
					t.Errorf("proposal %+v, want the head's date judged with the head alone", f)
				}
			}
			closesIn(t, dir, 1, characterize.AnswerForm)
		})
		t.Run("an image of the default's form whose head is its controller's own has that head stated over the default's",
			func(t *testing.T) {
				dir := authortest.Empty(t)
				levelled(t, dir, "cap", "L3")
				levelled(t, dir, "l4", "L4")
				levelled(t, dir, "own", "L5", machines.Replace("machines/levels.yaml",
					`empty: {headers: [[Content-Length, "${length}"], [Date, "${date}"]]}`,
					`empty: {headers: [[Content-Length, "${length}"], [OData-Version, "4.0"], [Date, "${date}"]]}`))
				fs := named(t, unstated(t, dir), "cap", characterize.AnswerForm)
				if got := yamlOf(fs, characterize.AnswerForm, "/images"); !strings.Contains(got, "version: L5\n") ||
					strings.Contains(got, "notFound") || !strings.Contains(got, "        empty:\n          value:\n"+
					"            - [Content-Length, \"0\"]\n            - [OData-Version, \"4.0\"]\n") {
					t.Errorf("image entry proposed %q, want the fifth image's head alone", got)
				}
			})
		t.Run("a guess is proposed again as the captures show it", func(t *testing.T) {
			for guess, want := range map[string][2]string{"empty": {at + "/from", "capture\n"},
				"page": {at, "value: empty\nfrom: capture\n"}} {
				dir := stating(t, probed(t, "plain"), "  errors:\n    notFound: {value: "+guess+", from: provisional}\n")
				if got := yamlOf(fragments(t, proposals(t, dir)), characterize.AnswerForm, want[0]); got != want[1] {
					t.Errorf("a guess of %s: proposed %q at %s, want %q", guess, got, want[0], want[1])
				}
			}
		})
		t.Run("captures that differ under a key that reads no image are judged", func(t *testing.T) {
			dir := authortest.Empty(t)
			levelled(t, dir, "cap", "L3")
			levelled(t, dir, "x", "X1", missingPage)
			fs := named(t, unstated(t, dir), "cap", characterize.AnswerForm)
			i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
			if i < 0 || fs[i].YAML != "" || len(fs[i].Judgements) != 1 ||
				!strings.HasSuffix(fs[i].Judgements[0], "propose the image key first") ||
				yamlOf(fs, characterize.AnswerForm, heads+"empty") != "" {
				t.Errorf("proposals %+v, want the answer judged, and no head", fs)
			}
		})
	})
}

// The form of the tags is proposed over every capture of the family: the one most images show at the default, its
// judgements counted over the captures that show it, and each image that shows another apart.
func TestFamilyTags(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-140", func(t *testing.T) {
		const at = "/defaults/bodies/etag"
		t.Run("the form most images show is the default, and the other image apart, whichever is named", func(t *testing.T) {
			dir := authortest.Empty(t)
			levelled(t, dir, "cap", "L1")
			levelled(t, dir, "l3", "L3")
			for _, name := range []string{"t1", "t2", "t3"} {
				levelled(t, dir, name, "L4", tags12)
			}
			unstated(t, dir)
			for _, name := range []string{"cap", "t1"} {
				fs := named(t, dir, name, characterize.ETagForm)
				if got := yamlOf(fs, characterize.ETagForm, at); got != "value:\n  digits: 16\nfrom: capture\n" {
					t.Errorf("%s: default proposed %q, want the form two images show", name, got)
				}
				if got := yamlOf(fs, characterize.ETagForm, "/images"); got != "- line: ALPHA\n  channel: STD\n  version: L4\n"+
					"  profile:\n    bodies:\n      etag:\n        value:\n          digits: 12\n          upper: true\n"+
					"        from: capture\n" {
					t.Errorf("%s: image entry proposed %q, want the fourth image's form", name, got)
				}
			}
			closesIn(t, dir, 1, characterize.ETagForm)
		})
		t.Run("the judgement counts the tags of every capture that shows the form", func(t *testing.T) {
			seeded := machines.Replace("machines/levels.yaml", "etag: {digits: 16, quoted: true}",
				"etag: {digits: 16, quoted: true, seeded: true}")
			of := regexp.MustCompile(`^of ([0-9]+) tags of 16 digits, 0 are`)
			tags := func(names ...string) int {
				dir := authortest.Empty(t)
				for _, name := range names {
					levelled(t, dir, name, "L3", seeded)
				}
				fs := named(t, unstated(t, dir), names[0], characterize.ETagForm)
				if len(fs) != 1 || len(fs[0].Judgements) != 1 || of.FindStringSubmatch(fs[0].Judgements[0]) == nil {
					t.Fatalf("proposals %+v, want the drawn form, its tags counted", fs)
				}
				n, _ := strconv.Atoi(of.FindStringSubmatch(fs[0].Judgements[0])[1])
				return n
			}
			if one, two := tags("cap"), tags("cap", "two"); one == 0 || two != 2*one {
				t.Errorf("%d tags counted of one capture, %d of two that answer alike; want twice as many", one, two)
			}
		})
		t.Run("a capture whose tags are no hex is left out, and counted", func(t *testing.T) {
			dir := authortest.Empty(t)
			levelled(t, dir, "cap", "L3")
			levelled(t, dir, "odd", "L4", machines.Replace("machines/levels.yaml", `[ETag, "${etag}"]`,
				`[ETag, "\"v-1\""]`))
			fs := named(t, unstated(t, dir), "cap", characterize.ETagForm)
			if len(fs) != 1 || fs[0].YAML != "value:\n  digits: 16\nfrom: capture\n" || len(fs[0].Judgements) != 1 ||
				!strings.HasPrefix(fs[0].Judgements[0], "1 captures of the family show no tag of hex digits") {
				t.Errorf("proposals %+v, want the form of the other, the capture counted", fs)
			}
		})
		t.Run("a guess is proposed again as the captures show it", func(t *testing.T) {
			for guess, want := range map[string][2]string{"16": {at + "/from", "capture\n"},
				"12": {at, "value:\n  digits: 16\nfrom: capture\n"}} {
				dir := stating(t, probed(t, "plain"), "  bodies:\n    etag: {value: {digits: "+guess+"}, from: emulated}\n")
				if got := yamlOf(fragments(t, proposals(t, dir)), characterize.ETagForm, want[0]); got != want[1] {
					t.Errorf("a guess of %s digits: proposed %q at %s, want %q", guess, got, want[0], want[1])
				}
			}
		})
		t.Run("an image with no entry that shows another form of two answers is given one entry at a time",
			func(t *testing.T) {
				dir := authortest.Empty(t)
				levelled(t, dir, "cap", "L1")
				levelled(t, dir, "l3", "L3")
				levelled(t, dir, "both", "L4", missingPage, tags12)
				unstated(t, dir)
				all := fragments(t, proposals(t, dir))
				fs := of(all, characterize.ETagForm)
				i := slices.IndexFunc(fs, func(f fragment) bool { return f.At == at })
				if yamlOf(all, characterize.AnswerForm, "/images") == "" || i < 0 ||
					slices.ContainsFunc(fs, func(f fragment) bool {
						return f.YAML != ""
					}) || !slices.ContainsFunc(fs, func(f fragment) bool {
					return slices.ContainsFunc(f.Judgements, func(j string) bool {
						return strings.HasPrefix(j, "the run proposes another entry of the image")
					})
				}) {
					t.Errorf("proposals %+v, want the tags judged until the image's entry is in", all)
				}
				closesIn(t, dir, 2, characterize.AnswerForm, characterize.ETagForm)
			})
	})
}
