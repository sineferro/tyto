// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	theManager   = "/redfish/v1/Managers/1"
	accountsPath = nodetest.AccountsPath
	oemFrom      = "    oem:\n      value:\n"
)

// capturedAccount has the capture hold an account, and the set keep every user name that it may as a setting.
func capturedAccount() []machines.Change {
	const managers = "{resources: [/redfish/v1/Managers/1]"
	return append(nodetest.WithAccounts("counted"),
		machines.Replace(countedSet, managers+"}", managers+", pointers: [{pointer: /UserName, kind: string}]}"),
		machines.Replace(countedMachine, "name: Accounts, members: []}\n",
			"name: Accounts, members: ["+accountsPath+"/2]}\n  - path: "+accountsPath+"/2\n    style: bmc\n"+
				"    allow: GET, PATCH\n    build: ManagerAccount\n    version: v1_14_1\n"+
				"    body: {Name: Account, UserName: made, Password: \"****\", RoleId: Operator, Enabled: true}\n"))
}

// A check of the roost refuses an act there is not, and so does a start, which makes none.
func TestIPMIOEMActRefused(t *testing.T) {
	t.Parallel()
	mo, err := modelOf(startOf(t, "counted"))
	if err != nil {
		t.Fatal(err)
	}
	defer mo.Machine.Stop()
	var p profile.IPMI
	p.OEM.V = []profile.OEMCommand{{Act: "controller-reset"}}
	const want = "families/counted.yaml: /ipmi/oem/value/0/act: no act that a reset does"
	var bad *CommandError
	if _, err := mo.ipmiOEM(p); !errors.As(err, &bad) || bad.Error() != want {
		t.Errorf("%v, want %q", err, want)
	}
}

// What the machine can never have, or the capture does not, is refused.
func TestIPMIOEMRefused(t *testing.T) {
	t.Parallel()
	shows := func(source, form string) string {
		return "answer: [{value: \"00\"}, {source: \"" + source + "\", " + form + "}]"
	}
	sets := func(at, form string) string { return "write: {at: \"" + at + "\", " + form + "}" }
	const source, at = "answer/1/source", "write/at"
	for _, c := range []struct {
		name, row, key string
		want           error
	}{
		{"a key that is none", shows("card1", "integer: 1"), source, errNoSource},
		{"a key that the machine never holds", shows("q:card9.temp0", "integer: 1"), source, errNoSource},
		{"a number of a signal fixed in exponent form", shows("q:chassis.rate0", "integer: 1"), source, errFixed},
		{"a part there is not", shows("c:card9", "words: {present: 1}"), source, errNoPart},
		{"a word of no presence", shows("c:card1", "words: {Enabled: 1}"), "answer/1/words", errNoWord},
		{"words that leave out a state", shows("host.power", "words: {\"off\": 0, \"on\": 1}"), "answer/1/words", errFewWords},
		{"words that leave out a presence", shows("c:card1", "words: {present: 1}"), "answer/1/words", errFewWords},
		{"a word that the key never has", shows("host.power", "words: {\\\"On\\\": 1}"), "answer/1/words", errNoWord},
		{"a key that starts with no number", shows("host.power", "integer: 1"), source, controller.ErrOEMValue},
		{"a key that starts with another word", shows("q:card1.serial", "words: {other: 0}"), source, controller.ErrOEMValue},
		{"a key that starts with no version", shows("host.power", "version: device"), source, controller.ErrOEMValue},
		{"a place of no version", shows(theManager+"#/Name", "version: device"), source, controller.ErrOEMValue},
		{"no such resource", shows("/redfish/v1/Managers/2#/Name", "text: 8"), source, controller.ErrOEMPlace},
		{"an object", shows(theManager+"#/LogServices", "text: 8"), source, controller.ErrOEMPlace},
		{"a text that is no number", shows(theManager+"#/Name", "integer: 1"), source, controller.ErrOEMValue},
		{"a number past its bytes", shows("/redfish/v1/Chassis/1/Sensors/CardErrors#/Reading", "integer: 2"), source,
			controller.ErrOEMValue},
		{"a write at no property", sets(theManager+"#/Nothing", "text: 8"), at, controller.ErrOEMPlace},
		{"a write that no PATCH makes", sets(countedChassis+"#/AssetTag", "text: 8"), at, controller.ErrOEMSet},
		{"a write of an account's name", sets(accountsPath+"/2#/UserName", "text: 8"), at, controller.ErrOEMLive},
		{"a write of an account's password", sets(accountsPath+"/2#/Password", "text: 20"), at, controller.ErrOEMLive},
		{"an account's password", shows(accountsPath+"/2#/Password", "text: 20"), source, controller.ErrOEMLive},
		{"how many accounts there are", shows(accountsPath+"#/Members@odata.count", "integer: 1"), source, controller.ErrOEMLive},
		{"how many sessions there are", shows("/redfish/v1/SessionService/Sessions#/Members@odata.count", "integer: 1"), source,
			controller.ErrOEMLive},
		{"an entry of a log", shows(theManager+"/LogServices/Events/Entries/3#/Message", "text: 8"), source,
			controller.ErrOEMLive},
		{"how many entries a log has", shows(theManager+"/LogServices/Events/Entries#/Members@odata.count", "integer: 1"), source,
			controller.ErrOEMLive},
		{"an entity tag", shows(theManager+"#/@odata.etag", "text: 8"), source, controller.ErrOEMLive},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := refusal(t, "counted", append(capturedAccount(), machines.Replace(countedFamily, oemFrom,
				oemFrom+"        - {netFn: 0x34, command: 1, level: user, "+strings.ReplaceAll(c.row, "\\\"", "\"")+"}\n"),
				fixedRate)...)
			want := "families/counted.yaml: /ipmi/oem/value/0/" + c.key + ": " + c.want.Error()
			var bad *CommandError
			if !errors.As(err, &bad) || bad.Error() != want {
				t.Errorf("%v, want %q", err, want)
			}
		})
	}
}
