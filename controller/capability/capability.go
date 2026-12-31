// SPDX-License-Identifier: BSD-3-Clause

// Package capability is the behaviour a controller's data cannot say, as generic capabilities a controller set
// switches on by name and parameterises; platform.CapabilityNames lists them. A set of them is the controller's behaviour.
//
// Not every capability's behaviour is here. Firmware update, the event log, the event service, a replaced certificate's
// presentation, the certificates that clients post and the two session switches run in package controller, and this
// package only turns their parameters into controller.Writes. A few run elsewhere and build nothing here.
package capability

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// ErrConfig is a set of capabilities the capture or its parameters cannot run.
var ErrConfig = errors.New("capability: the capture or the parameters are not ones the capabilities can run")

// Context is what a set's capabilities run over: the controller, by its id, and its capture; the paths the capture
// holds of it; the system resource it powers and the computer that stands for; the host's POST states in order and
// its boot complete state, which post codes follow; and the BIOS attributes the tier-3 data says are enumerations,
// with the values each takes.
type Context struct {
	ID               string
	Source           controller.Recorded
	Paths            []string
	System, Computer string
	Post             []string
	Complete         string
	Enumerations     map[string][]string
	// Systems are the computers the system resources of the controller stand for, by their paths.
	Systems map[string]string
	// Hardware, Images and Ledger are what a firmware update runs over: the node's hardware, the images the tree's
	// platform names, and the ledger of the node's updates.
	Hardware *platform.Hardware
	Images   []platform.ImageEntry
	Ledger   *update.Ledger
	// Steps, Bundles and Bundle are what judges an update by the platform's firmware steps: the graph, every bundle of the
	// tree by name, and the bundle the node is at. Without Steps an update is judged by nothing.
	Steps   *platform.Steps
	Bundles map[string]platform.Bundle
	Bundle  string
	// Thresholds are where the controller shows the numbers of limits, which its clients may change there.
	Thresholds []ThresholdPlace
	// Attesting is what the attestation capability measures and signs with; nil where the node attests nothing.
	Attesting *Attesting
}

// Set is the capabilities one controller set runs, built over its capture.
type Set struct {
	id     string
	parts  []part
	owners map[controller.Place]judge // the part that judges and acts on each bound property
	staged *staged
	stored *stored
	post   *post
	reset  *reset
	acts   *machineActs
	update *update.Config
	attest *attest
	logs   []controller.EventLog
	events *controller.Events
	// certificate is the place that reads back the certificate the service presents; zero where none is replaced.
	certificate controller.Place
	// certificates are the collections that clients post certificates to.
	certificates []controller.CertificateCollection
	// keepSessions leaves an account's sessions in place when its password changes.
	keepSessions bool
	// resetKeeps leaves the sessions in place across a clean reset of the controller.
	resetKeeps bool
	// bootTargetStays leaves the boot override its target once the override is over.
	bootTargetStays bool
	// bootSettings is the settings resource that takes the boot override, with its system; nil for none.
	bootSettings map[string]string
	remarks      []string
}

// Remarks are what the set states that its capture makes no thing of, each to be read after the set's name: no refusal.
func (s *Set) Remarks() []string { return slices.Clone(s.remarks) }

// part is one capability as it runs: the places it writes or shows, its classes, and what it shows at a path.
type part interface {
	claims() []controller.Place
	properties(out map[controller.Place]controller.WriteRule)
	shown(path string, snap machine.Instant) []controller.Property
}

// judge is a part that judges and acts on the properties it binds.
type judge interface {
	check(p controller.Property) controller.Verdict
	act(props []controller.Property, snap machine.Instant) machine.Act
}

// The bounds on what a capability reads of its capture.
const (
	maxBody    = 4 << 20
	maxMembers = 256
)

// builder is how one capability, or the group of them that share a builder, is built from the capture.
type builder struct {
	group string
	build func(*Set, *building, platform.Capabilities) error
}

// builders build each capability a set names, by its name, in the order the platform declares them: the boot
// capabilities share the system's boot options, and a mirrored order reads them.
var builders = map[string]builder{
	"reset":               {"reset", buildReset},
	"boot-override":       {"boot", buildBoot},
	"boot-order":          {"boot", buildBoot},
	"mirrored-boot-order": {"mirror", buildMirror},
	"staged-settings":     {"staged", buildStaged},
	"stored-settings":     {"stored", buildStored},
	"post-code":           {"post", buildPost},
	"virtual-media":       {"media", buildMedia},
	"network-links":       {"links", buildNetworkLinks},
	"attestation":         {"attest", buildAttest},
	// desync runs in the controller's view of the machine, not in what it shows or judges.
	"firmware-update":     {"update", buildUpdate},
	"event-log":           {"events", buildEvents},
	"event-service":       {"events", buildEvents},
	"certificate-replace": {"certified", buildCertified},
	"machine-acts":        {"acts", buildMachineActs},
	"choices":             {"choices", buildChoices},
	"certificates":        {"certificates", buildCertificates},
	"desync":              {"desync", func(*Set, *building, platform.Capabilities) error { return nil }},
	// surface-life and load run in the surfaces' own lives, not in what a controller shows or judges.
	"surface-life": {"life", func(*Set, *building, platform.Capabilities) error { return nil }},
	"load":         {"life", func(*Set, *building, platform.Capabilities) error { return nil }},
	"password-keeps-sessions": {"keep", func(s *Set, _ *building, _ platform.Capabilities) error {
		s.keepSessions = true
		return nil
	}},
	"reset-keeps-sessions": {"survive", func(s *Set, _ *building, _ platform.Capabilities) error {
		s.resetKeeps = true
		return nil
	}},
}

// building is one build of a set: its context, and what more than one capability reads of the capture.
type building struct {
	ctx     Context
	system  *systemBody
	options *bootOptions
}

// systemBody is what the capabilities read of the system resource.
type systemBody struct {
	Boot struct {
		Enabled     string          `json:"BootSourceOverrideEnabled"`
		Target      string          `json:"BootSourceOverrideTarget"`
		Mode        string          `json:"BootSourceOverrideMode"`
		Allowed     json.RawMessage `json:"BootSourceOverrideTarget@Redfish.AllowableValues"`
		BootNext    json.RawMessage
		BootOptions ref
		BootOrder   []string
	}
	Bios, VirtualMedia, EthernetInterfaces ref
}

// New is the set of capabilities caps names, built over ctx. A capability not named does not run, and two that
// claim one place, or one within another, are refused.
func New(ctx Context, caps platform.Capabilities) (*Set, error) {
	s := &Set{id: ctx.ID, owners: map[controller.Place]judge{}}
	b := &building{ctx: ctx}
	var built []string
	for _, name := range caps.On() {
		c, ok := builders[name]
		if !ok {
			return nil, ErrConfig
		}
		if slices.Contains(built, c.group) {
			continue
		}
		built = append(built, c.group)
		if err := c.build(s, b, caps); err != nil {
			return nil, err
		}
	}
	buildThresholds(s, b)
	if overlapping(s.parts) {
		return nil, ErrConfig
	}
	for _, p := range s.parts {
		j, judges := p.(judge)
		rules := map[controller.Place]controller.WriteRule{}
		p.properties(rules)
		for pl, r := range rules {
			if judges && r.Class == controller.WriteBound {
				s.owners[pl] = j
			}
			if t, is := p.(*thresholds); is {
				s.owners[pl] = thresholdsAt{t, pl.Path}
			}
		}
	}
	s.remarks = append(s.remarks, s.unallowed(ctx.Source)...)
	return s, nil
}

// unallowed remarks on each resource that the set has a client PATCH and that src does not show to take one: whatever a set
// states of it, the controller answers by its captured Allow first. One that a stored pointer alone finds is not the set's
// word on that resource, so it is not one of these.
func (s *Set) unallowed(src controller.Recorded) []string {
	paths := map[string]bool{}
	for pl, r := range s.Properties() {
		if s.stored != nil && s.stored.swept[pl] {
			continue
		}
		if !r.ReadOnly && (r.Class == controller.WriteBound || r.Class == controller.WriteStored) {
			paths[pl.Path] = true
		}
	}
	var out []string
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		res, held := src.Captured(path)
		if !held || controller.Allows(res.Header, http.MethodPatch) {
			continue
		}
		why := "no Allow"
		if allowed(res.Header) {
			why = "an Allow without it"
		}
		out = append(out, "has a client PATCH "+path+", whose capture gives "+why+", so that every PATCH of it is answered 405: "+
			"add PATCH to the Allow of the resource in the capture")
	}
	return out
}

// overlapping says whether two parts claim one place, or one within the other, of a resource.
func overlapping(parts []part) bool {
	type claim struct {
		at    controller.Place
		owner int
	}
	byPath := map[string][]claim{}
	for i, p := range parts {
		for _, pl := range p.claims() {
			for _, c := range byPath[pl.Path] {
				if c.owner != i && (within(pl.Pointer, c.at.Pointer) || within(c.at.Pointer, pl.Pointer)) {
					return true
				}
			}
			byPath[pl.Path] = append(byPath[pl.Path], claim{pl, i})
		}
	}
	return false
}

// within says whether pointer is at or below the pointer above.
func within(pointer, above string) bool {
	return pointer == above || strings.HasPrefix(pointer, above+"/")
}

// systemOf is the system resource as captured, read once; an error where the context names none or the capture
// does not hold it whole.
func (b *building) systemOf() (*systemBody, error) {
	if b.system != nil {
		return b.system, nil
	}
	var sys systemBody
	if b.ctx.System == "" || b.ctx.Computer == "" || !body(b.ctx.Source, b.ctx.System, &sys) {
		return nil, ErrConfig
	}
	b.system = &sys
	return b.system, nil
}

// resolved is path with its leading {system} or {manager} replaced by the resource the capture names.
func (b *building) resolved(path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, "{system}"); ok {
		if _, err := b.systemOf(); err != nil {
			return "", err
		}
		return b.ctx.System + rest, nil
	}
	if rest, ok := strings.CutPrefix(path, "{manager}"); ok {
		m := ManagerOf(b.ctx.Source, b.ctx.System)
		if m == "" {
			return "", ErrConfig
		}
		return m + rest, nil
	}
	return path, nil
}

// collected are the paths of the members of collection, or where it is empty, of the one the system resource links as of says.
func (b *building) collected(collection string, of func(*systemBody) ref) ([]string, error) {
	at, err := b.resolved(collection)
	if err == nil && at == "" {
		var sys *systemBody
		if sys, err = b.systemOf(); err == nil {
			at = of(sys).ID
		}
	}
	paths, ok := members(b.ctx.Source, at)
	if err != nil || !ok {
		return nil, ErrConfig
	}
	return paths, nil
}

// Properties classes each property the capabilities write.
func (s *Set) Properties() map[controller.Place]controller.WriteRule {
	out := map[controller.Place]controller.WriteRule{}
	for _, p := range s.parts {
		p.properties(out)
	}
	return out
}

// Settings names the settings object that takes the writes of each live resource; none where writes of the live
// resource are refused.
func (s *Set) Settings() map[string]string {
	if s.staged == nil || s.staged.refuse {
		return nil
	}
	return map[string]string{s.staged.live: s.staged.pending}
}

// Live is the current settings resource the staged settings show from the machine; "" where they do not run.
func (s *Set) Live() string {
	if s.staged == nil {
		return ""
	}
	return s.staged.live
}

// Writes is base, a controller's write path, with the set's: its classes under base's, its settings object, its
// resets over the systems they act on, and, where another capability of it judges, acts or shows, the set as the
// behaviour.
func (s *Set) Writes(base controller.Writes) controller.Writes {
	w := base
	w.Properties = s.Properties()
	maps.Copy(w.Properties, base.Properties)
	w.Settings, w.KeepSessions, w.Update = s.Settings(), s.keepSessions, s.update
	w.ResetKeepsSessions, w.BootTargetStays, w.BootSettings = s.resetKeeps, s.bootTargetStays, s.bootSettings
	w.Logs, w.Events, w.Certificate, w.Certificates = s.logs, s.events, s.certificate, s.certificates
	for _, p := range s.parts {
		if _, keeps := p.(*stored); !keeps {
			w.Claimed = append(w.Claimed, p.claims()...)
		}
	}
	if s.reset != nil {
		w.Resets, w.Systems = s, s.reset.systems
	}
	if slices.ContainsFunc(s.parts, func(p part) bool {
		switch p.(type) {
		case *stored, *reset:
			return false
		}
		return true
	}) {
		w.Behaviour = s
	}
	return w
}

// Sourced are the values the capabilities run on that no capture supplied: the settings registry they stand in for,
// each setting judged with no enumeration, the settings stored as written, and the post codes shown.
func (s *Set) Sourced() []profile.Sourced {
	var out []profile.Sourced
	if s.staged != nil {
		out = append(out, s.staged.sourced()...)
	}
	if s.stored != nil {
		out = append(out, s.stored.sourced(s.id)...)
	}
	if s.post != nil {
		out = append(out, s.post.sourced()...)
	}
	return out
}

// Act implements controller.Behaviour: the acts of the capabilities that bind the write's properties, as one, nil where one of
// them is bound by none or is done by itself. Choices are one act however many they are.
func (s *Set) Act(path string, props []controller.Property, snap machine.Instant) machine.Act {
	if sole, _ := s.Sole(path, props); sole != "" {
		return nil
	}
	var owners []judge
	var chosen []*choice
	of := map[judge][]controller.Property{}
	for _, p := range props {
		by := s.owners[controller.Place{Path: path, Pointer: p.Pointer}]
		if by == nil {
			return nil
		}
		if c, ok := by.(*choice); ok {
			if chosen = append(chosen, c); len(chosen) > 1 {
				by = chosen[0]
			}
		}
		if of[by] == nil {
			owners = append(owners, by)
		}
		of[by] = append(of[by], p)
	}
	acts := make([]machine.Act, len(owners))
	for i, by := range owners {
		if _, ok := by.(*choice); ok {
			acts[i] = choosing(chosen, of[by])
		} else {
			acts[i] = by.act(of[by], snap)
		}
		if acts[i] == nil {
			return nil
		}
	}
	return machine.All(acts...)
}

// Sole implements controller.Behaviour: a value that names an act of the machine is done by itself.
func (s *Set) Sole(path string, props []controller.Property) (sole, other string) {
	i := slices.IndexFunc(props, func(p controller.Property) bool {
		_, names := s.owners[controller.Place{Path: path, Pointer: p.Pointer}].(*named)
		return names
	})
	if i < 0 || len(props) == 1 {
		return "", ""
	}
	if i == 0 {
		return props[0].Pointer, props[1].Pointer
	}
	return props[i].Pointer, props[0].Pointer
}

// Check implements controller.Behaviour.
func (s *Set) Check(path string, p controller.Property, _ machine.Instant) controller.Verdict {
	if owner := s.owners[controller.Place{Path: path, Pointer: p.Pointer}]; owner != nil {
		return owner.check(p)
	}
	return controller.Unjudged
}

// Shown implements controller.Behaviour: what every capability shows at path.
func (s *Set) Shown(path string, _ []byte, snap machine.Instant) []controller.Property {
	var out []controller.Property
	for _, p := range s.parts {
		out = append(out, p.shown(path, snap)...)
	}
	return out
}

// Form implements controller.Behaviour: the form the machine acts state of method at path.
func (s *Set) Form(method, path string, props []controller.Property, _ machine.Instant) controller.ActionOutcome {
	if s.acts == nil {
		return controller.ActionOutcome{}
	}
	return s.acts.form(method, path, props)
}

// actor is a part that carries out actions.
type actor interface {
	action(path string, props []controller.Property) controller.ActionOutcome
}

// Action implements controller.Behaviour: the action of the first capability that takes it.
func (s *Set) Action(path string, props []controller.Property, snap machine.Instant) controller.ActionOutcome {
	if s.attest != nil {
		if acted := s.attest.action(path, props, snap); acted.Verdict != controller.Unjudged {
			return acted
		}
	}
	for _, p := range s.parts {
		if a, ok := p.(actor); ok {
			if acted := a.action(path, props); acted.Verdict != controller.Unjudged {
				return acted
			}
		}
	}
	return controller.ActionOutcome{}
}

// body is the captured body at path, decoded into v; false for one the capture does not hold whole.
func body(src controller.Recorded, path string, v any) bool {
	res, ok := src.Captured(path)
	return ok && res.Status/100 == 2 && len(res.Body) <= maxBody && json.Unmarshal(res.Body, v) == nil
}

type ref struct {
	ID string `json:"@odata.id"`
}

// members are the paths a captured collection lists.
func members(src controller.Recorded, path string) ([]string, bool) {
	var c struct{ Members []ref }
	if !body(src, path, &c) || len(c.Members) > maxMembers {
		return nil, false
	}
	out := make([]string, len(c.Members))
	for i, m := range c.Members {
		out[i] = m.ID
	}
	return out, true
}

// ManagerOf is the manager the system at system, as src holds it, names first as managing it; "" for none.
func ManagerOf(src controller.Recorded, system string) string {
	var sys struct {
		Links struct{ ManagedBy []ref }
	}
	if !body(src, system, &sys) || len(sys.Links.ManagedBy) == 0 {
		return ""
	}
	return sys.Links.ManagedBy[0].ID
}

// Managers are the managers that the service root of src lists, in its order; none where it lists none.
func Managers(src controller.Recorded) []string {
	var root struct{ Managers ref }
	if !body(src, "/redfish/v1", &root) {
		return nil
	}
	out, _ := members(src, root.Managers.ID)
	return out
}

// ResetManager is the first of managers whose resource in src advertises a reset; "" for none.
func ResetManager(src controller.Recorded, managers []string) string {
	for _, path := range managers {
		var m struct {
			Actions struct {
				Reset *struct{} `json:"#Manager.Reset"`
			}
		}
		if body(src, path, &m) && m.Actions.Reset != nil {
			return path
		}
	}
	return ""
}

// item is the machine's text at the region item of computer, "" for none valid.
func item(snap machine.Instant, computer, name string) string {
	return text(snap, statekey.Region(computer, name))
}

func text(snap machine.Instant, key statekey.Key) string {
	v, ok := snap.Value(key)
	if !ok || v.Validity != machine.Valid {
		return ""
	}
	return v.Text
}

// quoted is s as a JSON string.
func quoted(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// unquoted is the text of v, a string's own or another value's as written, and whether v is a string.
func unquoted(v json.RawMessage) (text string, isString bool) {
	if v[0] == '"' && json.Unmarshal(v, &text) == nil {
		return text, true
	}
	return string(v), false
}

// single is the one string v holds, alone or as a list of one.
func single(v json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s, true
	}
	var l []string
	if json.Unmarshal(v, &l) == nil && len(l) == 1 {
		return l[0], true
	}
	return "", false
}

// unique says whether no entry of list stands in it twice.
func unique(list []string) bool {
	seen := map[string]bool{}
	for _, e := range list {
		if seen[e] {
			return false
		}
		seen[e] = true
	}
	return true
}

// in judges a string value against the values a list takes.
func in(v json.RawMessage, list []string) controller.Verdict {
	var s string
	switch {
	case v[0] != '"' || json.Unmarshal(v, &s) != nil:
		return controller.TypeError
	case !slices.Contains(list, s):
		return controller.NotInList
	}
	return controller.Passed
}
