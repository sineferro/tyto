// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/redfish/dmtf"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/update"
)

// registries is a capture of a message registry V 1.0 behind one of attributes, and of a file of V 1.1 whose registry it
// does not hold.
func registries() files {
	return files{
		"/redfish/v1/Registries":     `{"Members":[{"@odata.id":"/r/a"},{"@odata.id":"/r/v11"},{"@odata.id":"/r/v10"}]}`,
		"/r/a":                       `{"Registry":"Attributes.1.0","Location":[{"Uri":"/r/a.json"}]}`,
		"/r/a.json":                  registryBody,
		"/r/v11":                     `{"Registry":"V.1.1","Location":[{"Uri":"/gone"}]}`,
		"/r/v10":                     `{"Registry":"V.1.0","Location":[{"Language":"en"},{"Uri":"/r/v10.json"}]}`,
		"/r/v10.json":                `{"Messages":{"Plain":{"Message":"All done.","NumberOfArgs":0},` + long + two + `}}`,
		"/redfish/v1/Registries/odd": `7`,
	}
}

var long = `"Long":{"Message":"` + strings.Repeat("x", maxText+1) + `"},`

const two = `"Two":{"Message":"Sent '%1' to '%2'.","NumberOfArgs":2}`

func TestSaying(t *testing.T) {
	args := func(as ...string) platform.TaskMessage { return platform.TaskMessage{MessageArgs: as} }
	success, _ := dmtf.BaseMessage("Success")
	for name, c := range map[string]struct {
		id     string
		stated platform.TaskMessage
		want   update.Said
	}{
		"a text of the capture's registry with no place": {"V.1.0.Plain", platform.TaskMessage{},
			update.Said{Text: "All done.", Args: []string{}}},
		"one asked for by its version to the patch": {"V.1.0.3.Plain", platform.TaskMessage{},
			update.Said{Text: "All done.", Args: []string{}}},
		"one whose places the data fills": {"V.1.0.Two", args("a", "%1"),
			update.Said{Text: "Sent 'a' to '%1'.", Args: []string{"a", "%1"}}},
		"one whose places nothing fills":     {"V.1.0.Two", platform.TaskMessage{}, update.Said{}},
		"one with an argument too few":       {"V.1.0.Two", args("a"), update.Said{Args: []string{"a"}}},
		"one past the bound of a text":       {"V.1.0.Long", platform.TaskMessage{}, update.Said{}},
		"a message the registry lacks":       {"V.1.0.Other", platform.TaskMessage{}, update.Said{}},
		"one of a version the capture lacks": {"V.1.2.Plain", platform.TaskMessage{}, update.Said{}},
		"one of a registry not held whole":   {"V.1.1.Plain", platform.TaskMessage{}, update.Said{}},
		"an id of no registry":               {"Plain", platform.TaskMessage{}, update.Said{}},
		"a Base message of a capture with no such registry": {"Base.1.8.Success", platform.TaskMessage{},
			update.Said{Text: success.Text, Args: []string{}}},
		"a message named as a Base one is, of another registry": {"Other.1.8.Success", platform.TaskMessage{}, update.Said{}},
		"a Base message of another major version":               {"Base.2.0.Success", platform.TaskMessage{}, update.Said{}},
		"a text the data gives over the registry's": {"V.1.0.Plain", platform.TaskMessage{Message: "Done with %1.",
			MessageArgs: []string{"a"}}, update.Said{Text: "Done with a.", Args: []string{"a"}}},
	} {
		t.Run(name, func(t *testing.T) {
			got := saying(registries(), &platform.FirmwareUpdate{
				Phases: &platform.PhaseSet{Verify: platform.VerifyPhase{Messages: []string{c.id}}},
				Task:   platform.UpdateTask{Messages: map[string]platform.TaskMessage{c.id: c.stated}}})[c.id]
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("says %#v, want %#v", got, c.want)
			}
		})
	}
	t.Run("a Base registry of the capture's own is the one asked", func(t *testing.T) {
		src := files{"/redfish/v1/Registries": `{"Members":[{"@odata.id":"/r/b"}]}`,
			"/r/b":      `{"Registry":"Base.1.8.1","Location":[{"Uri":"/r/b.json"}]}`,
			"/r/b.json": `{"Messages":{"Success":{"Message":"As captured."}}}`}
		r := registered{src: src, read: map[string]map[string]string{}}
		if got := r.text("Base.1.8.Success"); got != "As captured." {
			t.Errorf("text = %q, want the capture's", got)
		}
		if got := r.text("Base.1.8.Created"); got != "" {
			t.Errorf("a message the capture's registry lacks = %q, want none", got)
		}
	})
}

// A message that a set names for a Task and that nothing gives a text of is remarked on once. The one that a failed fetch ends
// in where the set names none is not the set's.
func TestUnsaidRemark(t *testing.T) {
	remark := func(id string) string {
		return "names the task message " + id + ", and neither it nor a registry of its capture gives a text for that with " +
			"each of its places filled, so that a task shows it with no Message: give its text in the set's task.messages"
	}
	p := &platform.FirmwareUpdate{Fetch: &platform.UpdateFetch{},
		Phases: &platform.PhaseSet{Transfer: platform.TransferPhase{Messages: []string{"Lost"}},
			Verify: platform.VerifyPhase{Messages: []string{"V.1.0.Two", "V.1.0.Plain", "Lost", "Known"}}},
		Refusals: map[string]platform.UpdateRefusal{"bad": {Task: &platform.TaskRefusal{Messages: []string{"Lost", "Bad"}}}},
		Task: platform.UpdateTask{Messages: map[string]platform.TaskMessage{"Known": {Message: "Known."},
			"V.1.0.Two": {MessageArgs: []string{"one of two"}}}}}
	for name, c := range map[string]struct {
		failed []string
		want   []string
	}{
		"a failed fetch that the set does not name": {nil, []string{remark("Bad"), remark("Lost"), remark("V.1.0.Two")}},
		"one that it names": {[]string{platform.TransferFailed},
			[]string{remark("Bad"), remark("Lost"), remark(platform.TransferFailed), remark("V.1.0.Two")}},
	} {
		p.Phases.Apply.Messages = c.failed
		if got := unsaid(p, saying(registries(), p)); !slices.Equal(got, c.want) {
			t.Errorf("%s: remarks %q, want %q", name, got, c.want)
		}
	}
}

// FuzzRegistered reads any registry and its file: a text taken is within the bound.
func FuzzRegistered(f *testing.F) {
	f.Add(registries()["/r/v10"], registries()["/r/v10.json"], "V.1.0.Plain")
	f.Add(`{"Registry":"V.1.0.0","Location":[]}`, `{"Messages":null}`, "V.1.0.Two")
	f.Add(`{"Registry":7}`, `{"Messages":{"":{}}}`, "...")
	f.Fuzz(func(t *testing.T, file, doc, id string) {
		r := registered{src: files{"/redfish/v1/Registries": `{"Members":[{"@odata.id":"/f"}]}`, "/f": file, "/r/v10.json": doc},
			read: map[string]map[string]string{}}
		if got := r.text(id); len(got) > maxText {
			t.Fatalf("a text of %d bytes", len(got))
		}
	})
}
