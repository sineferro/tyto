// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

const aboutAPI = "The operator API of one node, by which a test or a person reads and changes the simulated machine " +
	"while the tool under test talks to its controllers.\n\n" +
	"Every call bears a token of the node's, as `Authorization: Bearer <token>`. The admin's may do everything. It is the " +
	"one that `tyto serve` was given in `TYTO_ADMIN_TOKEN` or by `--admin-token-file`, or else the one that it printed as " +
	"it started. A node may have others that may only read, from `TYTO_ADMIN_READ_TOKEN` or `--admin-read-token-file`. " +
	"Such a token is enough for the calls whose `x-read-only-token` is true, and every other call answers it with 403. An " +
	"answer leaves out what may be a secret for it, as the member's description says. There is no login and no " +
	"session.\n\n" +
	"A write is an act. Its name is its operation id, by which a scenario and `schedule-add` know it. The names in a " +
	"body, as those of computers, parts, controllers and feeds, are those of the hardware file, which says what " +
	"the machine is. A controller set says how a controller behaves, and a bundle which firmware versions go " +
	"together. All of them are in the roost that the node was started from. A body has no members but those that " +
	"are here, none is null, and no text is empty unless this says that it may be. An instant is of the node's " +
	"clock unless this says otherwise, in RFC 3339. A length of time is a text such as `20ms`, `90s` or " +
	"`1h30m`.\n\n" +
	"A node serves only the calls that it has a part for, and only those are in the document that it gives at " +
	"`/admin/v1/openapi.json`. A node that only replays a capture has no machine, and none of the calls on one.\n\n" +
	"A call that is refused changes nothing. A 400, a 403, a 409 and a 503 have the body `{\"reason\": \"<word>\"}`, with a " +
	"word that is listed at each call, and that of `machine-identity` names the number too, " +
	"and that of `alarms-set` the place in the alarm. Every other refusal is " +
	"a status with no body, but for those of `graphql`. Beside those " +
	"of each call, a path that the node does not have is answered with 404, and a method that a path does not take with 405, " +
	"where `Allow` has those that it does."

// The groups of the calls.
const (
	groupNode        = "Node"
	groupClock       = "Clock and schedule"
	groupMachine     = "Machine and power"
	groupParts       = "Parts"
	groupAlarms      = "Alarms"
	groupHost        = "Host"
	groupControllers = "Controllers"
	groupUpdates     = "Firmware updates"
	groupFaults      = "Faults and pins"
	groupSnapshots   = "Snapshots"
)

// groups are in the order in which a reader wants them.
var groups = []*huma.Tag{
	{Name: groupNode, Description: "What the node is, what its answers are worth, what it was asked, and which bundle " +
		"it serves."},
	{Name: groupClock, Description: "The node's own time, and the acts that wait for an instant of it."},
	{Name: groupMachine, Description: "What the simulated machine holds, the buttons of its computers, and its AC."},
	{Name: groupParts, Description: "What is done to the parts of the machine: their seats, links, health and " +
		"firmware, and the signals that they give."},
	{Name: groupAlarms, Description: "What the machine tells of itself in healths, logs, events and properties, and when."},
	{Name: groupHost, Description: "The software side of a computer: how its OS answers, its boot, its serial console, " +
		"and an image that installs it."},
	{Name: groupControllers, Description: "The controllers that show the machine: their resets, clocks, logs and " +
		"services, and where they go out of step with the machine."},
	{Name: groupUpdates, Description: "The firmware updates that clients ask the controllers for: what an image is, " +
		"and which updates are refused or held."},
	{Name: groupFaults, Description: "What the node does to an answer on its way to a client, and the values that it " +
		"shows whatever the machine does."},
	{Name: groupSnapshots, Description: "The state of the machine and of its controllers at one instant, to be put " +
		"back later."},
}

// callText is what the document says of a call.
type callText struct {
	group, summary, text string
	example              string            // a body that the call takes, in JSON; none for a call with no body
	refuses              []string          // the reasons that it can give, each a key of reasonTexts
	means                map[string]string // what a reason says of this call, where reasonTexts is not enough
	params               map[string]string
}

// reasonText is what a reason says to a client, and the status that it comes with.
type reasonText struct {
	status int
	text   string
}

// describeCall writes the texts of a call. One that has none is left so, which a test finds.
func describeCall(op *huma.Operation) {
	t := callTexts[op.OperationID]
	op.Summary, op.Description = t.summary, t.text
	if t.group != "" {
		op.Tags = []string{t.group}
	}
	for _, p := range op.Parameters {
		p.Description = t.params[p.Name]
	}
	if op.RequestBody != nil && t.example != "" {
		op.RequestBody.Content["application/json"].Example = json.RawMessage(t.example)
	}
	for code, r := range op.Responses {
		if status, _ := strconv.Atoi(code); status >= http.StatusBadRequest {
			r.Description = t.refusal(status, op.MaxBodyBytes)
			if op.Metadata[question] == true {
				r.Description = strings.NewReplacer(" There is no body.", inItsForm, " The answer has none.", inItsForm).
					Replace(r.Description)
			}
		} else if r.Description == http.StatusText(status) {
			r.Description = "The answer."
			if r.Content == nil {
				r.Description = "It is done. There is no body."
			}
		}
	}
}

// inItsForm is said of a refusal of a question where other calls have no body.
const inItsForm = " The body is as for every refusal of a question."

// refusal describes the answer of status to a call that reads max bytes of a body.
func (t callText) refusal(status int, max int64) string {
	switch status {
	case http.StatusUnauthorized:
		return "The call bears no token of the node's. There is no body."
	case http.StatusForbidden:
		return "Forbidden, with this reason:\n\n- `" + readOnly + "`: " + reasonTexts[readOnly].text
	case http.StatusRequestEntityTooLarge:
		return fmt.Sprintf("The call's body has more than %d bytes. The answer has none.", max)
	case http.StatusInternalServerError:
		return "The node could not do it. There is no body."
	}
	list := ""
	for _, word := range t.refuses {
		if r := reasonTexts[word]; r.status == status {
			text, own := t.means[word]
			if !own {
				text = r.text
			}
			list += "\n- `" + word + "`: " + text
		}
	}
	if list == "" {
		return http.StatusText(status) + ", with its reason. This call gives none so far."
	}
	return http.StatusText(status) + ", with one of these reasons:\n" + list
}

// describe writes the texts of the API as a whole, of the groups that it has a call of, and of the members of its bodies.
func describe(o *huma.OpenAPI) {
	o.Info.Description = aboutAPI
	o.Components.SecuritySchemes["bearer"].Description =
		"A token of the node's. An answer of 401 says that a call bears none, and one of 403 that its token may only read."
	used := map[string]bool{}
	for _, item := range o.Paths {
		for _, op := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch} {
			if op != nil {
				used[callTexts[op.OperationID].group] = true
			}
		}
	}
	o.Tags = slices.DeleteFunc(slices.Clone(groups), func(g *huma.Tag) bool { return !used[g.Name] })
	for name, s := range o.Components.Schemas.Map() {
		for member, of := range s.Properties {
			of.Description = fieldTexts[name][member]
		}
	}
}
