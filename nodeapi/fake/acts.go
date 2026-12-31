// SPDX-License-Identifier: BSD-3-Clause

package fake

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/libhootl/hwid"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
)

// answer is what a node answers an act: its status, the reason of a refusal, and the body of one that is done, "" for none.
type answer struct {
	status int
	reason string
	body   string
}

func (a answer) err() error {
	switch {
	case a.status/100 == 2:
		return nil
	case a == noSuchAct:
		return nodeapi.ErrNoAct
	}
	return &nodeapi.Refusal{Status: a.status, Reason: a.reason}
}

var (
	done       = answer{status: 204}
	tooLarge   = answer{status: 413}
	badBody    = answer{status: 400, reason: "bad-body"}
	invalid    = answer{status: 400, reason: "invalid"}
	noSuchAct  = answer{status: 404}
	absent     = answer{status: 409, reason: "absent"}
	guestClock = answer{status: 409, reason: "host-vm-clock"}
)

type (
	feedBody struct {
		Feed string `json:"feed"`
	}
	questionBody struct {
		Query string `json:"query"`
	}
	computerBody struct {
		Computer string `json:"computer"`
	}
	linkBody struct {
		Component string `json:"component"`
		Width     *int   `json:"width"`
	}
	portBody struct {
		Component string `json:"component"`
		Width     *int   `json:"width"`
		Computer  string `json:"computer"`
		Port      string `json:"port"`
		Up        *bool  `json:"up"`
	}
	linksBody struct {
		Links []portBody `json:"links"`
	}
	takeBody struct {
		Name string `json:"name"`
	}
	cableBody struct {
		Computer string `json:"computer"`
		Port     string `json:"port"`
		Out      *bool  `json:"out"`
	}
	componentBody struct {
		Component string `json:"component"`
	}
	stallBody struct {
		Phase string `json:"phase"`
	}
	conditionBody struct {
		Component string `json:"component"`
		Health    string `json:"health"`
	}
	inputBody struct {
		Signal string         `json:"signal"`
		Value  jsontext.Value `json:"value"` // by which null is told from none
	}
	inputsBody struct {
		Inputs []inputBody `json:"inputs"`
	}
	chooseBody struct {
		Component string `json:"component"`
		Choice    string `json:"choice"`
		Slot      string `json:"slot"`
		Value     string `json:"value"`
	}
	replaceBody struct {
		Component string                       `json:"component"`
		Serial    *string                      `json:"serial"`
		Identity  map[string]string            `json:"identity"`
		Resources map[string]map[string]string `json:"resources"`
	}
	levelBody struct {
		Bundle string `json:"bundle"`
	}
	advanceBody struct {
		By string `json:"by"`
	}
	scaleBody struct {
		Scale *float64 `json:"scale"`
	}
)

// act is what a does once it is made, or nil and the refusal of its name or of its body's shape. The names in the body are
// looked at only when it is made.
func (n *Node) act(a nodeapi.Act) (func() answer, answer) {
	switch a.Name {
	case "machine-ac-loss":
		return shaped(a, func(b feedBody) bool { return b.Feed != "" }, func(b feedBody) answer { return n.feed(b.Feed, false) })
	case "machine-ac-restore":
		return shaped(a, func(b feedBody) bool { return b.Feed != "" }, func(b feedBody) answer { return n.feed(b.Feed, true) })
	case "machine-button":
		return shaped(a, func(b computerBody) bool { return b.Computer != "" }, n.button)
	case "machine-link":
		return shaped(a, func(b linkBody) bool {
			return b.Component != "" && b.Width != nil && *b.Width >= 0 && *b.Width <= 64
		}, n.link)
	case "machine-remove", "machine-misseat", "machine-reseat":
		if !n.cfg.Seats {
			return nil, noSuchAct
		}
		return shaped(a, func(b componentBody) bool { return b.Component != "" },
			func(b componentBody) answer { return n.seat(b.Component, a.Name) })
	case Stall:
		return shaped(a, func(b stallBody) bool { return b.Phase != "" }, func(b stallBody) answer {
			if b.Phase != "apply" {
				return invalid
			}
			n.stalls++
			return answer{status: 200, body: fmt.Sprintf(`{"id":%d}`, n.stalls)}
		})
	case nodeapi.MachineLinks:
		if raw, _ := json.Marshal(a.Body); len(raw) > nodeapi.MaxLinksBody {
			return nil, tooLarge
		}
		return shaped(a, func(b linksBody) bool {
			return len(b.Links) > 0 && len(b.Links) <= nodeapi.MaxLinks && !slices.ContainsFunc(b.Links, misshapen)
		}, n.links)
	case nodeapi.SnapshotTake:
		if n.cfg.Bare {
			return nil, noSuchAct
		}
		return shaped(a, func(b takeBody) bool { return b.Name != "" && len(b.Name) <= 64 }, n.take)
	case nodeapi.Question:
		if n.cfg.Old {
			return nil, noSuchAct
		}
		return shaped(a, func(b questionBody) bool { return b.Query != "" }, func(questionBody) answer {
			return answer{status: 200, body: fmt.Sprintf(`{"data":{"seed":%q}}`, n.seed)}
		})
	case "machine-cable":
		return shaped(a, func(b cableBody) bool { return b.Computer != "" && b.Port != "" && b.Out != nil }, n.cable)
	case "machine-condition":
		return shaped(a, func(b conditionBody) bool {
			return b.Component != "" && slices.Contains([]string{"ok", "warning", "critical"}, b.Health)
		}, n.condition)
	case "machine-input":
		return shaped(a, inputBody.shaped, func(b inputBody) answer { return n.inputs(inputsBody{[]inputBody{b}}) })
	case nodeapi.MachineInputs:
		if raw, _ := json.Marshal(a.Body); len(raw) > nodeapi.MaxInputsBody {
			return nil, tooLarge
		}
		return shaped(a, func(b inputsBody) bool {
			return len(b.Inputs) > 0 && len(b.Inputs) <= nodeapi.MaxInputs &&
				!slices.ContainsFunc(b.Inputs, func(in inputBody) bool { return !in.shaped() })
		}, n.inputs)
	case "machine-choose":
		return shaped(a, func(b chooseBody) bool {
			return b.Component != "" && b.Choice != "" && b.Slot != "" && b.Value != ""
		}, n.choose)
	case "machine-replace":
		return shaped(a, replaceBody.shaped, n.replace)
	case "machine-identity", "machine-baseline":
		if n.cfg.Old {
			return nil, noSuchAct
		}
		if a.Name == "machine-baseline" {
			return shaped(a, func(baselineBody) bool { return true }, n.baseline)
		}
		return shaped(a, numbersBody.shaped, n.renumber)
	case nodeapi.AlarmsSet, nodeapi.AlarmsClear, nodeapi.AlarmsEnable:
		if n.cfg.Bare || n.cfg.Old {
			return nil, noSuchAct
		}
		if raw, _ := json.Marshal(a.Body); a.Name == nodeapi.AlarmsSet && len(raw) > nodeapi.MaxAlarmBody {
			return nil, tooLarge
		}
		switch a.Name {
		case nodeapi.AlarmsSet:
			return shaped(a, alarmShaped, n.alarmsSet)
		case nodeapi.AlarmsClear:
			return shaped(a, func(b alarmBody) bool { return b.Name != "" }, n.alarmsClear)
		}
		return shaped(a, enableBody.shaped, n.alarmsEnable)
	case nodeapi.LimitsSet, nodeapi.LimitsClear:
		if n.cfg.Bare || n.cfg.Old {
			return nil, noSuchAct
		}
		if a.Name == nodeapi.LimitsSet {
			return shaped(a, func(b limitBody) bool { return b.Signal != "" && b.Limit != "" && b.Number != nil }, n.limitsSet)
		}
		return shaped(a, func(b limitBody) bool { return b.Signal != "" && b.Number == nil }, n.limitsClear)
	case Level:
		return shaped(a, func(b levelBody) bool { return b.Bundle != "" }, func(levelBody) answer { n.newLife(); return done })
	case "clock-advance":
		return shaped(a, func(b advanceBody) bool { d, err := time.ParseDuration(b.By); return err == nil && d > 0 }, n.advance)
	case "clock-scale":
		return shaped(a, func(b scaleBody) bool { return b.Scale != nil && *b.Scale >= 0 }, n.setScale)
	}
	return nil, noSuchAct
}

func shaped[B any](a nodeapi.Act, ok func(B) bool, do func(B) answer) (func() answer, answer) {
	raw, err := json.Marshal(a.Body)
	var b B
	if err != nil || json.Unmarshal(raw, &b, json.RejectUnknownMembers(true)) != nil || !ok(b) {
		return nil, badBody
	}
	return func() answer { return do(b) }, answer{}
}

func (n *Node) feed(name string, on bool) answer {
	if name != n.cfg.Feed && !slices.Contains(n.cfg.Feeds, name) {
		return invalid
	}
	if len(n.cfg.Feeds) > 0 {
		n.put(Supply(name), nodeapi.Value{Text: map[bool]string{true: "on", false: "off"}[on]})
		on = slices.ContainsFunc(append([]string{n.cfg.Feed}, n.cfg.Feeds...),
			func(feed string) bool { return n.state[Supply(feed)].Text == "on" })
	}
	switch {
	case on && n.state[NodePower].Text == "ac-off":
		n.put(NodePower, nodeapi.Value{Text: "standby"})
	case !on:
		n.put(NodePower, nodeapi.Value{Text: "ac-off"})
		n.put(HostPower, nodeapi.Value{Text: "off"})
	}
	return done
}

// button presses the button whatever the machine makes of it: without AC that is nothing, and no refusal.
func (n *Node) button(b computerBody) answer {
	switch {
	case b.Computer != computer:
		return invalid
	case n.state[NodePower].Text == "ac-off":
	case n.state[HostPower].Text == "on":
		n.put(HostPower, nodeapi.Value{Text: "off"})
		n.put(NodePower, nodeapi.Value{Text: "standby"})
	default:
		n.frozen = true
		n.put(NodePower, nodeapi.Value{Text: "main"})
		n.put(HostPower, nodeapi.Value{Text: "on"})
	}
	return done
}

func (n *Node) link(b linkBody) answer {
	if own, ok := n.cfg.Links[b.Component]; !ok || *b.Width > own {
		return invalid
	}
	if n.has(b.Component, statekey.FaultAbsent) {
		return absent
	}
	n.setLink(b.Component, *b.Width)
	return done
}

func (n *Node) setLink(component string, width int) {
	if !n.cfg.Seats {
		n.put(regionKey(component, statekey.LinkWidth), nodeapi.Value{Text: strconv.Itoa(width)})
		return
	}
	n.put(regionKey(component, statekey.LinkSet), nodeapi.Value{Text: strconv.Itoa(width)})
	n.train(component)
}

func (n *Node) has(component, fault string) bool {
	_, is := n.state[faultKey(component, fault)]
	return is
}

// train has a link come up at what it is set to, at half its own width at most where its part sits badly.
func (n *Node) train(component string) {
	width, _ := strconv.Atoi(n.state[regionKey(component, statekey.LinkSet)].Text)
	switch {
	case n.has(component, statekey.FaultAbsent):
		width = 0
	case n.has(component, statekey.FaultMisseat):
		width = min(width, n.cfg.Links[component]/2)
	}
	n.put(regionKey(component, statekey.LinkWidth), nodeapi.Value{Text: strconv.Itoa(width)})
}

// seat takes a part out, has it sit badly, or seats it, which sets its link to the width of its own.
func (n *Node) seat(component, act string) answer {
	own, ok := n.cfg.Links[component]
	switch {
	case component == nodeapi.BMC && act == "machine-remove":
		n.put(faultKey(component, statekey.FaultAbsent), nodeapi.Value{})
		return done
	case component == nodeapi.BMC && act == "machine-reseat":
		n.remove(faultKey(component, statekey.FaultAbsent))
		return done
	case !ok:
		return invalid
	case act == "machine-remove":
		n.put(faultKey(component, statekey.FaultAbsent), nodeapi.Value{})
	case act == "machine-misseat" && n.has(component, statekey.FaultAbsent):
		return absent
	case act == "machine-misseat":
		n.put(faultKey(component, statekey.FaultMisseat), nodeapi.Value{})
	default:
		n.remove(faultKey(component, statekey.FaultAbsent))
		n.remove(faultKey(component, statekey.FaultMisseat))
		n.put(regionKey(component, statekey.LinkSet), nodeapi.Value{Text: strconv.Itoa(own)})
	}
	n.train(component)
	return done
}

func (b replaceBody) shaped() bool {
	return b.Component != "" && (b.Serial == nil || *b.Serial != "") && (b.Identity == nil || len(b.Identity) > 0) &&
		(b.Resources == nil || numbersBody{Resources: b.Resources}.shaped())
}

// replace puts another part in, with a serial number that is made up where none is stated. Its part number stays where none
// is stated. What else is not stated of it is made of the new serial number and of what the part of the start had, and is
// that itself with the serial number of the start. But the GUID of a port that is made from its MAC address follows one that
// is stated.
func (n *Node) replace(b replaceBody) answer {
	serial := statekey.Serial(b.Component).String()
	first, is := n.first[serial]
	if b.Serial == nil {
		if !is {
			return badBody
		}
		n.made++
		text := fmt.Sprintf("%s-MADE-%d", first, n.made)
		b.Serial = &text
	}
	if b.Resources != nil { // which are for a controller's part, and no such part has numbers here
		return invalid
	}
	stated := map[string]string{}
	for name, text := range b.Identity {
		key := statekey.Quantity(b.Component + "." + name)
		_, kind, _ := key.Identity()
		if was, has := n.first[key.String()]; !has || kind == statekey.SerialKind || kind.Fits(was, text) != nil {
			return invalid
		}
		stated[key.String()] = text
	}
	if !is || statekey.SerialKind.Fits("", *b.Serial) != nil {
		return invalid
	}
	for _, key := range slices.Sorted(maps.Keys(n.first)) {
		part, kind, port := statekey.Key(key).Identity()
		text, has := stated[key]
		if part != b.Component || kind == statekey.PartNumberKind && !has && *b.Serial != first {
			continue
		}
		switch {
		case kind == statekey.SerialKind:
			text = *b.Serial
		case !has && *b.Serial == first:
			text = n.first[key]
		case !has:
			text = *b.Serial + " in place of " + n.first[key]
			if kind == statekey.PortGUIDKind {
				text = cmp.Or(madeFrom(n.first, key, statekey.MAC(part, port), stated), text)
			}
		}
		n.put(key, nodeapi.Value{Text: text})
	}
	n.remove(faultKey(b.Component, statekey.FaultAbsent))
	n.remove(faultKey(b.Component, statekey.FaultMisseat))
	if own, linked := n.cfg.Links[b.Component]; linked {
		n.setLink(b.Component, own)
	}
	n.renewed[b.Component] = *b.Serial != first
	n.seq++ // tyto counts one more than it lists
	return done
}

// madeFrom is the GUID of a part's port that follows the MAC address stated for it, "" where none is or the GUID that it had was
// not made from its own.
func madeFrom(had map[string]string, guid string, mac statekey.Key, stated map[string]string) string {
	like, was, is := hwid.Read(had[guid]), hwid.Read(had[mac.String()]), hwid.Read(stated[mac.String()])
	a, ok := is.Address()
	if !ok || !slices.Contains(was.GUIDs(), like) {
		return ""
	}
	return string(a.As(like))
}

// misshapen is a link that is neither a part's nor a port's.
func misshapen(b portBody) bool {
	part := b.Component != "" && b.Width != nil && *b.Width >= 0 && *b.Width <= 64
	port := b.Computer != "" && b.Port != "" && b.Up != nil
	return part == port || part && (b.Computer != "" || b.Port != "" || b.Up != nil)
}

func (n *Node) links(b linksBody) answer {
	named := map[string]bool{}
	for _, l := range b.Links {
		own, ok := n.cfg.Links[l.Component]
		ok = ok && *l.Width <= own
		if l.Port != "" {
			ok = l.Computer == computer && slices.Contains(n.cfg.Cards, l.Port)
		}
		if at := l.Component + "/" + l.Port; !ok || named[at] {
			return invalid
		} else {
			named[at] = true
		}
	}
	if slices.ContainsFunc(b.Links, func(l portBody) bool { return n.has(l.Component, statekey.FaultAbsent) }) {
		return absent
	}
	defer n.atOnce(len(n.history), n.now())
	for _, l := range b.Links {
		switch {
		case l.Port == "":
			n.setLink(l.Component, *l.Width)
		case *l.Up:
			n.remove(linkDownKey(l.Port))
		default:
			n.put(linkDownKey(l.Port), nodeapi.Value{})
		}
	}
	return done
}

// atOnce has all changes from that one on be of one instant.
func (n *Node) atOnce(from int, now time.Time) {
	for i := range n.history[from:] {
		n.history[from+i].At = now
	}
}

func (n *Node) cable(b cableBody) answer {
	switch {
	case b.Computer != computer || !slices.Contains(n.cfg.Cards, b.Port):
		return invalid
	case *b.Out:
		n.put(cableKey(b.Port), nodeapi.Value{})
	default:
		n.remove(cableKey(b.Port))
	}
	return done
}

func (n *Node) condition(b conditionBody) answer {
	if !slices.Contains(n.cfg.Detectors, b.Component) {
		return invalid
	}
	n.put(regionKey(b.Component, statekey.HealthRegion), nodeapi.Value{Text: b.Health})
	return done
}

// plain is the form of a number that an input takes.
var plain = regexp.MustCompile(`^-?[0-9]{1,9}(\.[0-9]{1,6})?$`)

// shaped takes an input without a value, which is taken back.
func (b inputBody) shaped() bool {
	return b.Signal != "" && (b.Value == nil || b.Value.Kind() == '"' && b.text() != "")
}

func (b inputBody) text() string {
	text, _ := jsontext.AppendUnquote(nil, b.Value)
	return string(text)
}

func (n *Node) inputs(b inputsBody) answer {
	named := map[string]bool{}
	for _, in := range b.Inputs {
		if !slices.Contains(n.cfg.Inputs, in.Signal) || named[in.Signal] || in.Value != nil && !plain.MatchString(in.text()) {
			return invalid
		}
		named[in.Signal] = true
	}
	defer n.atOnce(len(n.history), n.now())
	for _, in := range b.Inputs {
		if key := statekey.Input(in.Signal).String(); in.Value == nil {
			n.remove(key)
		} else {
			n.put(key, nodeapi.Value{Text: in.text()})
		}
	}
	return done
}

func (n *Node) choose(b chooseBody) answer {
	if b.Component+"."+b.Choice != n.cfg.Choice || b.Slot != statekey.Active || !slices.Contains(Choices, b.Value) {
		return invalid
	}
	n.put(statekey.Slot(b.Component, b.Choice, b.Slot).String(), nodeapi.Value{Text: b.Value})
	return done
}

func (n *Node) advance(b advanceBody) answer {
	if n.cfg.Guest {
		return guestClock
	}
	d, _ := time.ParseDuration(b.By)
	n.from = n.from.Add(d)
	if !n.busy.After(n.now()) {
		for _, restore := range n.restores {
			restore()
		}
		n.busy, n.restores = time.Time{}, nil
	}
	return n.shown()
}

func (n *Node) setScale(b scaleBody) answer {
	switch f := *b.Scale; {
	case n.cfg.Guest:
		return guestClock
	case f != 0 && (f < 1e-3 || f > 1e3):
		return answer{status: 400, reason: "bad-request"}
	default:
		n.from, n.baseFrom, n.scale = n.now(), n.base.Now(), f
	}
	return n.shown()
}

// shown is the clock, as an act on it is answered.
func (n *Node) shown() answer {
	body, _ := json.Marshal(struct {
		Now   time.Time `json:"now"`
		Scale float64   `json:"scale"`
	}{n.now(), n.scale})
	return answer{status: 200, body: string(body)}
}
