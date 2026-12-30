// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
)

// A Task's messages say what the platform's data and the capture's message registry say of them, and of one that neither
// knows the id and the severity alone.
func TestTaskMessages(t *testing.T) {
	t.Run("T-UPDATE-004", func(t *testing.T) {
		const inventory = "  - path: /redfish/v1/UpdateService/FirmwareInventory\n"
		resource := func(path, build, body string) string {
			return "  - path: " + path + "\n    style: bmc\n    allow: GET\n    build: " + build + "\n    version: v1_0_0\n" +
				"    body: {Name: Registry, " + body + "}\n"
		}
		r := phasedNode(t, "", "",
			machines.Replace("machines/update.yaml", inventory, "  - path: /redfish/v1/Registries\n    style: bmc\n"+
				"    allow: GET\n    collection: {type: MessageRegistryFileCollection, name: Registries, "+
				"members: [/redfish/v1/Registries/Synth]}\n"+
				resource("/redfish/v1/Registries/Synth", "MessageRegistryFile",
					"Registry: Synth.1.0, Location: [{Language: en, Uri: /redfish/v1/Registries/Synth/file}]")+
				resource("/redfish/v1/Registries/Synth/file", "MessageRegistry",
					"Messages: {Begun: {Message: Update begun., NumberOfArgs: 0}}")+inventory),
			machines.Replace(phasedSet, "transfer: {messages: [Transfer]}", "transfer: {messages: [Synth.1.0.Begun, Transfer]}"),
			machines.Replace(phasedSet, "    task: {messages: {",
				"    task: {messages: {Verify: {message: Checking %1., messageArgs: [the image]}, "))
		got := pushImage(t, r, imageGood)
		loc, _ := wire.Get(got.Headers, "Location")
		var tk struct{ Messages json.RawMessage }
		if err := json.Unmarshal(r.Fetch(t, "GET", loc).Body, &tk); err != nil {
			t.Fatal(err)
		}
		const want = `[{"MessageId":"Synth.1.0.Begun","Message":"Update begun.","MessageArgs":[],"Severity":"OK"},` +
			`{"MessageId":"Transfer","Severity":"OK"},` +
			`{"MessageId":"Verify","Message":"Checking the image.","MessageArgs":["the image"],"Severity":"OK"}]`
		if string(tk.Messages) != want {
			t.Errorf("the Task's messages are %s, want %s", tk.Messages, want)
		}
	})
}
