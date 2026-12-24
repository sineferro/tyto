// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/platform/profile"
)

// Capabilities are the generic behaviours a controller set switches on, each by its name with its parameters, {}
// for none; one not named does not run. A path is absolute, or starts {system} or {manager}: the system resource the
// controller powers, and the manager its capture links as managing it. Every field is a pointer to a type that checks
// its own parameters, and its YAML tag is the capability's name, which is how the rest of tyto knows it.
type Capabilities struct {
	Reset             *Reset             `yaml:"reset"`
	BootOverride      *BootOverride      `yaml:"boot-override"`
	BootOrder         *BootOrder         `yaml:"boot-order"`
	MirroredBootOrder *MirroredBootOrder `yaml:"mirrored-boot-order"`
	StagedSettings    *StagedSettings    `yaml:"staged-settings"`
	StoredSettings    *StoredSettings    `yaml:"stored-settings"`
	PostCode          *PostCode          `yaml:"post-code"`
	VirtualMedia      *VirtualMedia      `yaml:"virtual-media"`
	NetworkLinks      *NetworkLinks      `yaml:"network-links"`
	// PasswordKeepsSessions leaves an account's sessions in place when its password changes, for a machine
	// characterised that way; without it a change ends them.
	PasswordKeepsSessions *PasswordKeepsSessions `yaml:"password-keeps-sessions"`
	// ResetKeepsSessions leaves the Redfish sessions in place across a reset of the exposing controller, for a machine
	// characterised that way, whose service saves them as it exits cleanly; without it a reset ends them. It holds for
	// the operator's reset, the manager's graceful restart and a Cold Reset over IPMI. A forced restart, a loss of AC, a
	// factory default, the boot of a controller whose own image was dark until its part was replaced, a restart of one
	// that its load had hung and a reset that finds the service stuck are no clean exit, and end them all the same, as do
	// a move to another level and the node's own restart after a panic. No reset keeps an IPMI session.
	ResetKeepsSessions *ResetKeepsSessions `yaml:"reset-keeps-sessions"`
	// Desync makes the controller report state out of step with the machine's, for the effects it names.
	Desync *Desync `yaml:"desync"`
	// SurfaceLife gives each surface of the exposing controller a life of its own.
	SurfaceLife *SurfaceLife `yaml:"surface-life"`
	// Ladder gives the controller a load ladder, which its load climbs and falls.
	Ladder *Ladder `yaml:"load"`
	// FirmwareUpdate takes a firmware image pushed to the update service.
	FirmwareUpdate *FirmwareUpdate `yaml:"firmware-update"`
	// Attestation measures the parts it names from the machine and shows the symptoms an operator arms on them. A part's
	// integrity resource shows its measurements as captured while its serial and the active versions of its firmware are
	// those the node started with, and drawn from them once either moves. An integrity resource it does not name is
	// served as captured.
	Attestation *Attestation `yaml:"attestation"`
	// EventLog grows the controller's logs from the machine's events, by a model of each. A log starts with the entries
	// its capture holds, oldest first, and appends an entry for each event of the machine its triggers match, dated by
	// the controller's clock, which is the node's until a client sets it over IPMI or at its DateTime; an operator's act
	// appends one by its name. The DateTime of its service shows that clock, where no client writes it. A log the set does
	// not name is served as captured and never grows. Every whole number under it, as capacity, sensorNumber and
	// eventType, is decimal digits with no leading zero, or 0x and lowercase hexadecimal digits: 1_000, +8 and 010 are
	// refused. Two logs whose service names one LogService are refused, by roost check, and by a controller where
	// {system} or {manager} makes them one path.
	EventLog *EventLog `yaml:"event-log"`
	// EventService sends what the event logs append as events, by push and on a stream: to each destination subscribed
	// in the subscriptions its captured event service links, and to each client of its captured server-sent event
	// stream. A push that fails is tried again as the captured service states it.
	EventService *EventService `yaml:"event-service"`
	// CertificateReplace replaces the certificate the controller's Redfish service presents, and keeps its private key,
	// in clear, in every snapshot until a factory default. It takes the certificate service's ReplaceCertificate action
	// at the target the captured service advertises, for the certificate at Certificate: a CertificateString holding a
	// PEM certificate and its matching private key, an RSA key of 2048 to 8192 bits, an ECDSA key on P-256, P-384 or
	// P-521, or an Ed25519 key. Each new connection is presented the replacement; one already open keeps its own. A
	// replacement survives a reset, and refuses a move to a level whose set does not replace that certificate until a
	// factory default restores the captured one. No refusal quotes a value.
	CertificateReplace *CertificateReplace `yaml:"certificate-replace"`
	// MachineActs has the writes it states do machine acts.
	MachineActs *MachineActs `yaml:"machine-acts"`
}

// param is what every capability's parameters do: hold themselves to their forms.
type param interface{ check() error }

var paramType = reflect.TypeFor[param]()

// walkCapabilities is the capability names of t, a struct whose every field is an exported pointer to a param, tagged
// with a name no other field has, in field order. It reads types alone, so a field no value reaches still fails.
func walkCapabilities(t reflect.Type) ([]string, error) {
	if t.Kind() != reflect.Struct {
		return nil, errors.New("not a struct")
	}
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		switch {
		case !f.IsExported():
			return nil, fmt.Errorf("field %s is not exported", f.Name)
		case f.Type.Kind() != reflect.Pointer || !f.Type.Implements(paramType):
			return nil, fmt.Errorf("field %s is not a pointer to a param", f.Name)
		case name == "" || name == "-":
			return nil, fmt.Errorf("field %s has no name", f.Name)
		case slices.Contains(names, name):
			return nil, fmt.Errorf("field %s repeats the name %s", f.Name, name)
		}
		names = append(names, name)
	}
	return names, nil
}

var capabilityNames = func() []string {
	names, err := walkCapabilities(reflect.TypeFor[Capabilities]())
	if err != nil {
		panic("platform: " + err.Error())
	}
	return names
}()

// CapabilityNames are the names of every capability a set may switch on, in the order Capabilities declares them.
func CapabilityNames() []string { return slices.Clone(capabilityNames) }

// On is the names of the capabilities c switches on, in the order Capabilities declares them.
func (c Capabilities) On() []string {
	var on []string
	v := reflect.ValueOf(c)
	for i, name := range capabilityNames {
		if !v.Field(i).IsNil() {
			on = append(on, name)
		}
	}
	return on
}

// check holds each capability the set names to its parameters' forms.
func (c Capabilities) check() error {
	v := reflect.ValueOf(c)
	for i := range v.NumField() {
		if p := v.Field(i); !p.IsNil() {
			if err := p.Interface().(param).check(); err != nil {
				return err
			}
		}
	}
	return nil
}

// ResetAct is what a system's reset does to the computer it stands for.
type ResetAct string

// The acts a system's reset can do to the computer it stands for.
const (
	ActOn        ResetAct = "on"
	ActOff       ResetAct = "off"
	ActShutdown  ResetAct = "shutdown"
	ActRestart   ResetAct = "restart"
	ActNMI       ResetAct = "nmi"
	ActButton    ResetAct = "button"
	ActHostReset ResetAct = "host-reset"
	ActDCCycle   ResetAct = "dc-cycle"
	ActACCycle   ResetAct = "ac-cycle"
)

// ResetActs lists every ResetAct.
var ResetActs = []ResetAct{ActOn, ActOff, ActShutdown, ActRestart, ActNMI, ActButton, ActHostReset, ActDCCycle,
	ActACCycle}

// TransferProtocols are the DMTF transfer protocols an image URL can be read for, each with the URL schemes it reads;
// "" is an image that names no scheme, as host/path or //host/path.
var TransferProtocols = map[string][]string{"CIFS": {"", "smb", "cifs"}, "FTP": {"ftp"}, "SFTP": {"sftp"},
	"HTTP": {"http"}, "HTTPS": {"https"}, "NFS": {"nfs"}, "SCP": {"scp"}, "TFTP": {"tftp"}}

// Reset switches a system's reset on, and gives the act each of its ResetTypes does over the defaults.
type Reset struct {
	Acts map[string]ResetAct `yaml:"acts"`
}

func (r *Reset) check() error {
	unknown := func(a ResetAct) bool { return !slices.Contains(ResetActs, a) }
	if len(r.Acts) > maxCapEntries || !values(slices.Collect(maps.Keys(r.Acts))) ||
		slices.ContainsFunc(slices.Collect(maps.Values(r.Acts)), unknown) {
		return errors.New("a reset act unnamed, out of bounds or of no act a reset does")
	}
	return nil
}

// MachineActs are the writes a controller takes as machine acts, each in the one form stated.
type MachineActs struct {
	// Acts are the forms, each of one write.
	Acts []MachineAct `yaml:"acts"`
}

// MachineAct is one form, doing Act to the computer of the system Path is at or under.
type MachineAct struct {
	// Path is an action's target, taken by a POST, or a resource, a write of which is taken by a PATCH.
	Path string `yaml:"path"`
	// Pointer is where the body holds the value that names the act: the action's parameter, or the property written.
	Pointer string `yaml:"pointer"`
	// Value is the text the body holds there.
	Value string `yaml:"value"`
	// Act is what the form does, as a reset act.
	Act ResetAct `yaml:"act"`
	// Method, where given, is the one method, POST or PATCH, that takes the form, in place of the one its path implies.
	Method string `yaml:"method,omitempty"`
}

func (m *MachineActs) check() error {
	if len(m.Acts) == 0 || len(m.Acts) > maxCapEntries {
		return errors.New("machine acts that state no form, or more than the bound")
	}
	seen := map[[4]string]bool{}
	for _, a := range m.Acts {
		form := [4]string{a.Taken(), a.Path, a.Pointer, a.Value}
		if seen[form] || !atPath(a.Path) || !atPointer(a.Pointer) || strings.Contains(a.Pointer, "@") || !value(a.Value) ||
			!slices.Contains(ResetActs, a.Act) || a.Method != "" && a.Method != "POST" && a.Method != "PATCH" {
			return errors.New("a machine act given twice, or not at a path and pointer, of a value, a reset act and a method")
		}
		seen[form] = true
	}
	return nil
}

// Taken is the method that takes a form: the one it states, else POST for an action and PATCH for a resource.
func (a MachineAct) Taken() string {
	switch {
	case a.Method != "":
		return a.Method
	case strings.Contains(a.Path, "/Actions/"):
		return "POST"
	}
	return "PATCH"
}

// BootOverride takes the system's boot override and next boot; the lists are the values it takes, the defaults
// where not given. TargetAfterOnce is what the target shows once a boot has taken a one-time override, or a factory
// default any: none, the default, or keep, the target it had. Either way the next boot shows null.
type BootOverride struct {
	Modes           []string `yaml:"modes"`
	Enablements     []string `yaml:"enablements"`
	TargetAfterOnce string   `yaml:"targetAfterOnce"`
}

// The words of TargetAfterOnce; "" takes the first.
var onceTargets = []string{"", "none", "keep"}

func (o *BootOverride) check() error {
	if !values(o.Modes) || !values(o.Enablements) {
		return errors.New("a boot override list out of bounds")
	}
	if !slices.Contains(onceTargets, o.TargetAfterOnce) {
		return errors.New("a boot override target after a once boot out of its words")
	}
	return nil
}

// BootOrder takes the system's boot order, a permutation of its boot options.
type BootOrder struct{}

func (*BootOrder) check() error { return nil }

// MirroredBootOrder is a resource that holds the boot order and mode as its own list of entries, written at Pointer
// and ModePointer and shown at the show pointers, those written where none is given; no mode is taken where no
// ModePointer is. An entry names a boot option by its device, the text after DeviceAfter in the entry, found in the
// option's display name; with none, an entry names no option.
type MirroredBootOrder struct {
	Resource        string   `yaml:"resource"`
	Pointer         string   `yaml:"pointer"`
	ModePointer     string   `yaml:"modePointer"`
	ShowPointer     string   `yaml:"showPointer"`
	ShowModePointer string   `yaml:"showModePointer"`
	Modes           []string `yaml:"modes"`
	DeviceAfter     string   `yaml:"deviceAfter"`
}

func (m *MirroredBootOrder) check() error {
	if !atPath(m.Resource) || !atPointer(m.Pointer) || !optional(m.ModePointer, atPointer) ||
		!optional(m.ShowPointer, atPointer) || !optional(m.ShowModePointer, atPointer) ||
		m.ModePointer != "" && len(m.Modes) == 0 || !values(m.Modes) || len(m.DeviceAfter) > maxCapValue {
		return errors.New("a mirrored boot order without its resource, pointers or modes")
	}
	return nil
}

// StagedSettings takes the settings Resource holds at Attributes, the system's BIOS and its attributes where not
// given, through the settings object it links: Object names it, else it is the one linked below the system or the
// resource. LivePatch says whether a write of the current settings is staged or refused, Copy whether the settings
// object shows the changes alone or every setting, and ApplyOn whether they apply at the next POST or at once. Where the
// settings name an attribute registry the capture holds, it judges each write in place of Enumerations, and the setting's
// captured kind too, so a value either refuses is refused; a password reads back as null. Elsewhere each setting's
// captured kind and Enumerations do.
type StagedSettings struct {
	Resource   string `yaml:"resource"`
	Attributes string `yaml:"attributes"`
	Object     string `yaml:"object"`
	LivePatch  string `yaml:"livePatch"`
	Copy       string `yaml:"copy"`
	ApplyOn    string `yaml:"applyOn"`
	// Enumerations are the values each BIOS attribute takes where it is an enumeration, by the attribute's name.
	Enumerations map[string][]string `yaml:"enumerations,omitempty"`
	// ApplyFailure is how an apply an operator fails shows, refused with `applyOn: immediate`; none where the set
	// states none.
	ApplyFailure *ApplyFailure `yaml:"applyFailure,omitempty"`
}

// ApplyFailure is an apply that fails: the ids of the messages it may show in the current settings'
// `@Redfish.Settings` `Messages`, and whether it leaves the staged settings kept or emptied.
type ApplyFailure struct {
	// Messages are the ids of the messages a failed apply may show, at most 8; an operator arms one by its id.
	Messages []string `yaml:"messages"`
	// Settings is `kept` where the staged settings outlive the failure and `emptied` where it empties them.
	Settings string `yaml:"settings"`
}

// applyLeaves are the ways a failed apply leaves the staged settings.
var applyLeaves = []string{"kept", "emptied"}

// The bounds on the BIOS enumerations of a set.
const (
	maxEnumerated = 4096
	maxValues     = 256
)

func (s *StagedSettings) check() error {
	if !optional(s.Resource, atPath) || !optional(s.Attributes, atPointer) || !optional(s.Object, atPath) ||
		!slices.Contains(livePatches, s.LivePatch) || !slices.Contains(copies, s.Copy) ||
		!slices.Contains(applyOns, s.ApplyOn) {
		return errors.New("staged settings at a path or pointer not well formed, or a switch out of its positions")
	}
	if len(s.Enumerations) > maxEnumerated {
		return errors.New("more enumerated attributes than a BIOS holds")
	}
	notID := func(m string) bool { return !messageName.MatchString(m) }
	if a := s.ApplyFailure; a != nil && (!slices.Contains(applyLeaves, a.Settings) || len(a.Messages) == 0 ||
		len(a.Messages) > maxTaskMessages || slices.ContainsFunc(a.Messages, notID) ||
		len(slices.Compact(slices.Sorted(slices.Values(a.Messages)))) != len(a.Messages) || s.ApplyOn == "immediate") {
		return errors.New("a failed apply of no message, too many, one not an id or one given twice, leaving the " +
			"settings otherwise than kept or emptied, or of settings applied at once, which no boot applies")
	}
	for name, vals := range s.Enumerations {
		if name == "" || strings.Contains(name, "/") || len(vals) == 0 || len(vals) > maxValues ||
			slices.Contains(vals, "") || len(slices.Compact(slices.Sorted(slices.Values(vals)))) != len(vals) {
			return errors.New("an enumerated attribute with no name, no values, an empty value or one given twice")
		}
	}
	return nil
}

// StoredSettings keeps writes in the configuration store: every property at the top level of each resource but its
// annotations and identity, none within its objects, and each pointer wherever a captured body holds a value of its
// kind there.
type StoredSettings struct {
	Resources []string        `yaml:"resources"`
	Pointers  []StoredPointer `yaml:"pointers"`
}

// StoredPointer is a property kept wherever a captured body holds a value of its JSON kind at it.
type StoredPointer struct {
	Pointer string `yaml:"pointer"`
	Kind    string `yaml:"kind"`
}

func (s *StoredSettings) check() error {
	if len(s.Resources)+len(s.Pointers) == 0 || len(s.Resources) > maxCapEntries || len(s.Pointers) > maxCapEntries ||
		slices.ContainsFunc(s.Resources, func(r string) bool { return !atPath(r) || NotSettings(r) }) ||
		slices.ContainsFunc(s.Pointers, func(p StoredPointer) bool {
			return !atPointer(p.Pointer) || Unstored(p.Pointer) || !slices.Contains(storedKinds, p.Kind)
		}) {
		return errors.New("stored settings of nothing, of no settings, or of a resource or pointer not well formed")
	}
	return nil
}

// PostCode shows the host's post code at Pointer of Resource: Off while it is off, Init through its POST states in
// turn, and the captured code once it has booted.
type PostCode struct {
	Resource string   `yaml:"resource"`
	Pointer  string   `yaml:"pointer"`
	Off      string   `yaml:"off"`
	Init     []string `yaml:"init"`
}

func (p *PostCode) check() error {
	if !atPath(p.Resource) || !atPointer(p.Pointer) || !value(p.Off) || len(p.Init) == 0 || !values(p.Init) {
		return errors.New("a post code without its resource, pointer or codes")
	}
	return nil
}

// VirtualMedia takes the insert and eject actions of the slots of Collection, the system's where not given, for the
// transfer protocols named, an insert naming its protocol unless ProtocolOptional, when its image's scheme names it.
// An eject keeps the image and protocol shown where EjectKeepsImage says so.
type VirtualMedia struct {
	Collection       string   `yaml:"collection"`
	Protocols        []string `yaml:"protocols"`
	ProtocolOptional bool     `yaml:"protocolOptional"`
	EjectKeepsImage  bool     `yaml:"ejectKeepsImage"`
}

func (m *VirtualMedia) check() error {
	if !optional(m.Collection, atPath) || len(m.Protocols) == 0 ||
		slices.ContainsFunc(m.Protocols, func(p string) bool { _, ok := TransferProtocols[p]; return !ok }) {
		return errors.New("virtual media from a collection not a path, or of no protocol or one it cannot read")
	}
	return nil
}

// NetworkLinks shows each interface of Collection, the system's EthernetInterfaces where not given, with the LinkStatus
// LinkDown while its cable is pulled, and as captured otherwise. An interface whose captured body holds no LinkStatus, or
// a null one, is shown as captured.
type NetworkLinks struct {
	Collection string `yaml:"collection"`
}

func (n *NetworkLinks) check() error {
	if !optional(n.Collection, atPath) {
		return errors.New("network links from a collection not a path")
	}
	return nil
}

// PasswordKeepsSessions takes no parameters.
type PasswordKeepsSessions struct{}

func (*PasswordKeepsSessions) check() error { return nil }

// ResetKeepsSessions takes no parameters.
type ResetKeepsSessions struct{}

func (*ResetKeepsSessions) check() error { return nil }

// The effects a desync rule may match, which are the machine's acts as a controller issues them, and the events a
// deferred effect may wait for.
var (
	DesyncEffects = []string{"power-on", "power-off", "power-cycle", "boot-override", "boot-order", "settings", "media",
		"firmware-write"}
	DesyncUntil = []string{"host-reset", "dc-cycle", "ac-cycle", "controller-reset", "power-on"}
)

// hostEvents are the events a deferred effect may wait for that happen to the controller's computer.
var hostEvents = []string{"host-reset", "dc-cycle", "power-on"}

// The outcomes of a desynced effect and what the controller reports of it.
const (
	DesyncDropped  = "dropped"
	DesyncDeferred = "deferred"
	ReportsAsked   = "asked"
	ReportsTruth   = "truth"
)

// Desync is the effects a controller may drop or defer: it answers the write or the action with success, and then
// either does nothing or does it at a later event. Which attempts desync is armed by the operator, or stated by a
// pattern.
type Desync struct {
	// Effects are the rules, one for each effect the controller may desync.
	Effects []DesyncEffect `yaml:"effects"`
}

// DesyncEffect is one rule.
type DesyncEffect struct {
	// Effect is the machine's act as a controller issues it.
	Effect string `yaml:"effect"`
	// Outcome is dropped, where the success answer stands and nothing is done, or deferred, where it is done at Until.
	Outcome string `yaml:"outcome"`
	// Until is the event a deferred effect waits for: of the controller's own computer, of the controller itself for
	// controller-reset, and for ac-cycle of the node's mains, an AC cycle of any computer or the mains restored.
	Until string `yaml:"until,omitempty"`
	// Reports is what the controller shows of an effect it desyncs: the truth, or the value that was asked, which only a
	// stored value can show.
	Reports string `yaml:"reports,omitempty"`
	// Pattern, when given, makes the rule apply on its own; without it the rule applies only when armed.
	Pattern *DesyncPattern `yaml:"pattern,omitempty"`
}

// DesyncPattern says which attempts of an effect desync: every Every-th one from the Offset-th, counting from 0, or
// each with Probability, drawn from the node's seed.
type DesyncPattern struct {
	// Every is the period: one attempt of Every desyncs.
	Every int `yaml:"every,omitempty"`
	// Offset is which attempt of the period, counting from 0.
	Offset int `yaml:"offset,omitempty"`
	// Probability is the chance an attempt desyncs, above 0 and at most 1.
	Probability float64 `yaml:"probability,omitempty"`
}

func (d *Desync) check() error {
	var seen []string
	for _, e := range d.Effects {
		if slices.Contains(seen, e.Effect) || !e.valid() {
			return errors.New("a desync rule of an effect no machine has or one given twice, or one not well formed")
		}
		seen = append(seen, e.Effect)
	}
	if len(d.Effects) == 0 {
		return errors.New("no desync rules")
	}
	return nil
}

// valid says whether a rule is of a known effect and outcome, waits only where it defers and never for the event it is
// itself, reports the asked value only of an effect that is a stored one, and has a pattern of one kind within its bounds.
func (e DesyncEffect) valid() bool {
	power := strings.HasPrefix(e.Effect, "power-")
	switch {
	case !slices.Contains(DesyncEffects, e.Effect),
		e.Outcome != DesyncDropped && e.Outcome != DesyncDeferred,
		(e.Outcome == DesyncDeferred) != (e.Until != ""),
		e.Until != "" && !slices.Contains(DesyncUntil, e.Until),
		e.Effect == "power-on" && e.Until == "power-on",
		e.Reports != "" && e.Reports != ReportsAsked && e.Reports != ReportsTruth,
		e.Reports == ReportsAsked && power:
		return false
	}
	p := e.Pattern
	switch {
	case p == nil:
		return true
	case p.Every != 0:
		return p.Probability == 0 && p.Every > 0 && p.Offset >= 0 && p.Offset < p.Every
	}
	return p.Offset == 0 && p.Probability > 0 && p.Probability <= 1
}

// The states a surface's trigger may cause, and the bounds on a surface's life.
var SurfaceStates = []string{"stuck", "crashed", "restarting", "stale"}

const (
	maxSurfaceTriggers = 8
	maxSurfaceCount    = 1 << 16
	maxSurfaceRestart  = time.Hour
	// MaxSurfaceFor is the longest a surface's state may be set to last.
	MaxSurfaceFor = 24 * time.Hour
)

// SurfaceLife gives each surface the exposing controller serves a life of its own, apart from the controller's: it may
// be stuck, crashed, restarting or stale, by an act of the operator or by a trigger of its own load. A surface is named
// by its protocol.
type SurfaceLife struct {
	// Redfish is the life of the controller's Redfish service.
	Redfish *Surface `yaml:"redfish,omitempty"`
	// IPMI is the life of the IPMI over LAN that the controller's set states. Every whole number under it, as requests,
	// connections and sessions, is held to the forms of an event-log number.
	IPMI *Surface `yaml:"ipmi,omitempty"`
}

func (s *SurfaceLife) check() error {
	if s.Redfish == nil && s.IPMI == nil {
		return errors.New("a surface life of no surface")
	}
	if s.Redfish != nil {
		if err := s.Redfish.check(false); err != nil {
			return err
		}
	}
	if s.IPMI != nil {
		return s.IPMI.check(true)
	}
	return nil
}

// Surface is one surface's life.
type Surface struct {
	// Restart is how long a surface takes to come back after a crash: over zero and at most an hour, with no default.
	Restart time.Duration `yaml:"restart"`
	// Triggers are tried in order while the surface is up, and the first to fire wins; at most 8.
	Triggers []SurfaceTrigger `yaml:"triggers,omitempty"`
}

// SurfaceTrigger puts a surface in a state when a load holds.
type SurfaceTrigger struct {
	// When is the load that fires the trigger.
	When *SurfaceWhen `yaml:"when"`
	// State is the state the surface goes to.
	State string `yaml:"state"`
	// For ends the state, after which a stuck or crashed surface restarts and a stale one catches up: over zero and at
	// most a day, and never with restarting, which the surface's `restart` ends. Without it the state holds until the
	// operator or a reset of the controller ends it.
	For *time.Duration `yaml:"for,omitempty"`
}

// The caps of what a surface holds open where a profile gives none, connections of Redfish and sessions of IPMI, and the most
// connections that a profile may raise the first to.
const (
	DefaultConns    = 256
	MaxConns        = 1 << 16
	DefaultSessions = 15
)

// SurfaceWhen is the load that fires a trigger: exactly one of Requests with Within, Connections or Sessions, each written and
// not zero. Connections are Redfish's and Sessions IPMI's.
type SurfaceWhen struct {
	// Requests fires on the request that makes more than this many within the trailing Within of node time: from 1 to
	// 65536. Over IPMI the messages of a login, a ping and what is dropped are no requests.
	Requests *int `yaml:"requests,omitempty"`
	// Within is the window of Requests: over zero and at most an hour.
	Within *time.Duration `yaml:"within,omitempty"`
	// Connections fires when an accepted connection makes more than this many open at once: from 1 to 65536, and below
	// the connection cap of the controller's family.
	Connections *int `yaml:"connections,omitempty"`
	// Sessions fires when a login over IPMI makes more than this many sessions open at once: from 1, and below the session
	// cap of the controller's family, which is at most 63.
	Sessions *int `yaml:"sessions,omitempty"`
}

// Open is how many may be open at once, of Connections or of Sessions, nil for a load of requests.
func (w *SurfaceWhen) Open() *int { return cmp.Or(w.Connections, w.Sessions) }

// check holds the surface to its form; sessions says whether it is one that holds sessions rather than connections.
func (s *Surface) check(sessions bool) error {
	if s.Restart <= 0 || s.Restart > maxSurfaceRestart || len(s.Triggers) > maxSurfaceTriggers ||
		slices.ContainsFunc(s.Triggers, func(t SurfaceTrigger) bool { return !t.valid(sessions) }) {
		return errors.New("a surface with no restart, or one out of bounds, or a trigger not well formed")
	}
	return nil
}

// The words of a load ladder: where its last state holds, and the acts that clear it.
const (
	ScopeSurface    = "surface"
	ScopeController = "controller"
	ClearManager    = "manager-reset"
	ClearController = "controller-reset"
	ClearAC         = "ac-cycle"
)

// The scopes of a ladder's last state, and the acts that clear a state its load reached.
var (
	LoadScopes = []string{ScopeSurface, ScopeController}
	LoadClears = []string{ClearManager, ClearController, ClearAC}
)

// The bounds on a load ladder's step.
const (
	maxLoadDelay = time.Hour
	maxRetry     = 24 * time.Hour
)

// Ladder is the controller's load ladder. The requests it answers and the connections it holds raise it a step at a
// time, in this order: slower answers, then refusals, then connections taken and left silent, then the last state, each
// step reached once its `when` holds and the step below it is reached; a step not stated is passed over. A step steps
// back down as its `when` stops holding, or as its `for` ends, to the highest step below it whose `when` still holds.
// The last state draws, from the node's seed, self-recovery, by the chance `recovers`, or stuck: a recovering
// controller restarts, its sessions ending, and answers once it has booted; a stuck one answers nothing until an act of
// `clears`. The exposing controller's states are those of its Redfish surface. A relayed controller's states show to
// clients through the exposing controller, slower answers as slower answers and every other as its not-ready form; it
// counts only the requests relayed to it, and states no connections.
type Ladder struct {
	// Slow answers each request `delay` later.
	Slow *LadderStep `yaml:"slow,omitempty"`
	// Refusing answers each request with the controller's own error at `status`, 503 by default or 429, which states
	// `retryAfter`.
	Refusing *LadderStep `yaml:"refusing,omitempty"`
	// Silent takes connections and reads nothing from them; a step above it counts the connections alone.
	Silent *LadderStep `yaml:"silent,omitempty"`
	// Last is the state the ladder ends in, which states `recovers` and no `for`.
	Last *LadderStep `yaml:"last,omitempty"`
	// ServedOnly counts only the requests the controller answers with anything but 404, a 401 or 403 among them; without
	// it every request counts.
	ServedOnly bool `yaml:"servedOnly,omitempty"`
	// Scope is where a stuck last state holds: `surface`, the default, where a reset of the controller also ends it, or
	// `controller`, where only the acts of `clears` do.
	Scope string `yaml:"scope,omitempty"`
	// Clears are the acts that end a state the load reached, each once: `manager-reset` (through the Redfish service, while
	// it answers), `controller-reset` and `ac-cycle`, every one by default. Self-recovery always ends it.
	Clears []string `yaml:"clears,omitempty"`
}

// LadderStep is one step of a load ladder.
type LadderStep struct {
	// When is the load that reaches the step, as a surface trigger states it.
	When *SurfaceWhen `yaml:"when"`
	// For ends the step after this long: over zero and at most a day.
	For *time.Duration `yaml:"for,omitempty"`
	// Delay is how much later a slow step answers: over zero and at most an hour.
	Delay time.Duration `yaml:"delay,omitempty"`
	// Status is a refusing step's status: 503 or 429.
	Status int `yaml:"status,omitempty"`
	// RetryAfter is the `Retry-After` of a 429, in whole seconds from 1s to a day.
	RetryAfter time.Duration `yaml:"retryAfter,omitempty"`
	// Recovers is the chance the last step recovers by itself: from 0 to 1.
	Recovers *float64 `yaml:"recovers,omitempty"`
}

// Steps are the steps the ladder states, in its order, and their names.
func (l *Ladder) Steps() (steps []*LadderStep, names []string) {
	for i, s := range []*LadderStep{l.Slow, l.Refusing, l.Silent, l.Last} {
		if s != nil {
			steps, names = append(steps, s), append(names, loadSteps[i])
		}
	}
	return steps, names
}

// Clearing says whether act ends a state the load reached.
func (l *Ladder) Clearing(act string) bool {
	return len(l.Clears) == 0 || slices.Contains(l.Clears, act)
}

var loadSteps = []string{"slow", "refusing", "silent", "last"}

// fits says whether the ladder can be climbed on a relayed controller, which holds no connection of its own, or on an
// exposing one, whose silent surface reads no request.
func (l *Ladder) fits(relayed bool) bool {
	steps, _ := l.Steps()
	if relayed {
		return !slices.ContainsFunc(steps, func(s *LadderStep) bool { return s.When.Connections != nil })
	}
	return l.Silent == nil || l.Last == nil || l.Last.When.Connections != nil
}

func (l *Ladder) check() error {
	bad := errors.New("a load ladder with no step, a step not well formed, or a scope or clearing act that is none " +
		"or repeated")
	if l.Slow == nil && l.Refusing == nil && l.Silent == nil && l.Last == nil {
		return bad
	}
	for i, s := range []*LadderStep{l.Slow, l.Refusing, l.Silent, l.Last} {
		if s != nil && !s.valid(i) {
			return bad
		}
	}
	if l.Scope != "" && !slices.Contains(LoadScopes, l.Scope) ||
		slices.ContainsFunc(l.Clears, func(w string) bool { return !slices.Contains(LoadClears, w) }) ||
		len(slices.Compact(slices.Sorted(slices.Values(l.Clears)))) != len(l.Clears) {
		return bad
	}
	return nil
}

// valid holds the step at index i of the ladder's order to the fields that step takes.
func (s *LadderStep) valid(i int) bool {
	slow, refusing, last := i == 0, i == 1, i == 3
	switch {
	case s.When == nil || !s.When.valid(false):
	case s.For != nil && (last || *s.For <= 0 || *s.For > MaxSurfaceFor):
	case slow != (s.Delay != 0) || s.Delay < 0 || s.Delay > maxLoadDelay:
	case !refusing && (s.Status != 0 || s.RetryAfter != 0):
	case refusing && s.Status != 0 && s.Status != 503 && s.Status != 429:
	case (s.Status == 429) != (s.RetryAfter != 0) || s.RetryAfter < 0 || s.RetryAfter > maxRetry ||
		s.RetryAfter%time.Second != 0:
	case last != (s.Recovers != nil) || last && !(*s.Recovers >= 0 && *s.Recovers <= 1):
	default:
		return true
	}
	return false
}

// UpdatePhases are the phases an update runs in, which a refusal that ends a Task names.
var UpdatePhases = []string{"transfer", "verify", "apply", "activate"}

// The bounds on an update service: the image it takes, and the messages a refusal holds.
const (
	MaxImage        = 4 << 30
	maxTaskMessages = 8
)

// MaxFetchLimit is how long the fetch of a SimpleUpdate may take at most.
const MaxFetchLimit = 30 * time.Minute

// FetchProtocols are the transfer protocols a fetch may read.
var FetchProtocols = []string{"HTTP", "HTTPS"}

var (
	taskType    = regexp.MustCompile(`^#[A-Za-z]+\.v[0-9]+_[0-9]+_[0-9]+\.[A-Za-z]+$`)
	messageName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._]{0,127}$`)
)

// Attestation measures each part it names from the machine. The part's integrity resource shows measurements that follow
// the part's active firmware and identity: as captured while both are as the node started, and drawn from them
// otherwise. A symptom an operator arms on the part shows in the forms its entries of Shows state, beside what the
// symptom does to the measurements and the certificate. An integrity resource it does not name is served as captured.
type Attestation struct {
	// Parts are the parts measured, at most 64.
	Parts []AttestedPart `yaml:"parts"`
}

// AttestedPart is one part measured: its id in the hardware, the integrity resource its measurements are reported in,
// and the values each symptom shows while it stands.
type AttestedPart struct {
	// Part is the part's id in the hardware model.
	Part string `yaml:"part"`
	// Integrity is the path of the integrity resource its measurements are reported in, which no other part names.
	Integrity string `yaml:"integrity"`
	// Shows are the values each symptom shows while it stands, at most 64.
	Shows []SymptomForm `yaml:"shows,omitempty"`
}

// SymptomForm is a text value one symptom shows at a place, path#pointer, while it stands on the part.
type SymptomForm struct {
	// Symptom is the symptom the form shows for.
	Symptom string `yaml:"symptom"`
	// At is the place it shows at, as path#pointer.
	At string `yaml:"at"`
	// Value is the text it shows there.
	Value string `yaml:"value"`
}

// The symptoms an operator arms on a part: measurements its images do not give, its certificate missing, and the part
// running its recovery image.
const (
	SymptomMismatch           = "mismatch"
	SymptomMissingCertificate = "missing-certificate"
	SymptomRecovery           = "recovery"
)

// Symptoms are the symptoms an operator arms on a part, in the order a later one's form wins at a place two show.
var Symptoms = []string{SymptomMismatch, SymptomMissingCertificate, SymptomRecovery}

func (a *Attestation) check() error {
	if len(a.Parts) == 0 || len(a.Parts) > maxCapEntries {
		return errors.New("attestation of no part, or of more than a set may name")
	}
	parts, paths := map[string]bool{}, map[string]bool{}
	for _, p := range a.Parts {
		if !IsName(p.Part) || !atPath(p.Integrity) || parts[p.Part] || paths[p.Integrity] || len(p.Shows) > maxCapEntries {
			return errors.New("an attested part not a name, at a resource not a path, named twice, or of too many forms")
		}
		parts[p.Part], paths[p.Integrity] = true, true
		for _, f := range p.Shows {
			path, pointer, ok := strings.Cut(f.At, "#")
			if !slices.Contains(Symptoms, f.Symptom) || !ok || !atPath(path) || !atPointer(pointer) || !value(f.Value) {
				return errors.New("a symptom form of no symptom, at a place not well formed, or of no value")
			}
		}
	}
	return nil
}

// FirmwareUpdate takes a firmware image pushed to the update service's push URIs, as a body or in a multipart form,
// or fetched from the address a SimpleUpdate action names, and runs it as a Task. The image is hashed as it streams, up
// to MaxImage bytes, and kept nowhere. What its digest names is stated in the tree's images file or by the operator: the
// firmware it sets, or a refusal. Refusals are the forms an update is refused in, by name: an immediate answer, or a Task
// that ends in an exception. Mismatch names the one for an image no digest names where digests are stated, Busy the one
// for an update begun while another is under way, and TooLarge the one for an image over MaxImage; they answer as the
// family's unsupported, unsupported and malformed answers where not given. A SimpleUpdate action is unsupported unless
// Fetch is given.
type FirmwareUpdate struct {
	// MaxImage is the most bytes of an image, at most 4 GiB; 256 MiB where not given.
	MaxImage int64 `yaml:"maxImage,omitempty"`
	// Fetch lets a SimpleUpdate name an image to fetch, as `protocols`, which are among `HTTP` and `HTTPS`, and `limit`,
	// the most a fetch may take, at most 30m and 2m where not given. The fetch finishes before the update is answered.
	Fetch *UpdateFetch `yaml:"fetch,omitempty"`
	// Task is where the tasks of updates are made, as `collection` and `type`; the service's own where not given.
	Task UpdateTask `yaml:"task,omitempty"`
	// Refusals are the forms an update is refused in, by name; each is `now` (an answer in the family's forms: a
	// `status`, a `form` of `empty` or `redfish`, and a `messageId`) or `task` (a task that ends in an exception, in a
	// `phase` of `transfer`, `verify`, `apply` or `activate`, holding `messages` by id).
	Refusals map[string]UpdateRefusal `yaml:"refusals,omitempty"`
	// Mismatch names the refusal for an image no digest names.
	Mismatch string `yaml:"mismatch,omitempty"`
	// Busy names the refusal for an update begun while another runs.
	Busy string `yaml:"busy,omitempty"`
	// TooLarge names the refusal for an image over `maxImage`.
	TooLarge string `yaml:"tooLarge,omitempty"`
	// FetchFailed names the refusal for an image that could not be fetched, whatever the cause; where not given, a task
	// that ends in `Update.1.0.TransferFailed` in the transfer.
	FetchFailed string `yaml:"fetchFailed,omitempty"`
	// Targets, where given, has the controller honour the targets an update's request names: it names the refusal for a
	// target, a resource, that shows no firmware the controller flashes, and an update writes only the firmware its
	// targets name, all its image sets where they name none. Where it is not given, the request's targets are read under
	// their bounds and ignored.
	Targets string `yaml:"targets,omitempty"`
	// Phases, where given, has an accepted update run in phases on the node clock, each showing its messages in the
	// Task, in place of completing at once. Phases that state no message and no time are refused.
	Phases *PhaseSet `yaml:"phases,omitempty"`
	// Lock is what the controller refuses, in the `busy` form, while an update verifies or applies: `manager-reset`,
	// its own Manager's reset action, and `writes`, every other write but the update's own. Nothing is locked where it
	// is not given, as the standard has it; it is stated only with phases and a `busy` form that answers `now`, and is
	// never empty.
	Lock []string `yaml:"lock,omitempty"`
}

// LockWords are what an update's lock may name.
var LockWords = []string{"manager-reset", "writes"}

// PhaseSet are the phases an accepted update runs in. The transfer is the request itself and takes no node time;
// verify and apply take For each, at most an hour, an apply taking the time its firmware's rule states where it
// states one; activate lasts until the reset that realises the image.
type PhaseSet struct {
	Transfer TransferPhase `yaml:"transfer,omitempty"`
	Verify   VerifyPhase   `yaml:"verify,omitempty"`
	Apply    ApplyPhase    `yaml:"apply,omitempty"`
	Activate ActivatePhase `yaml:"activate,omitempty"`
}

// TransferPhase holds the messages, by id, the Task shows from the request.
type TransferPhase struct {
	Messages []string `yaml:"messages,omitempty"`
}

// VerifyPhase takes For, and holds the messages, by id, the Task shows while it does.
type VerifyPhase struct {
	For      time.Duration `yaml:"for,omitempty"`
	Messages []string      `yaml:"messages,omitempty"`
}

// ApplyPhase takes For unless a firmware's rule states its own time, and holds the messages, by id, the Task shows.
type ApplyPhase struct {
	For      time.Duration `yaml:"for,omitempty"`
	Messages []string      `yaml:"messages,omitempty"`
}

// ActivatePhase holds the messages, by id, the Task shows once the image waits for the reset that realises it.
type ActivatePhase struct {
	Messages []string `yaml:"messages,omitempty"`
}

func (p *PhaseSet) valid() bool {
	all := slices.Concat(p.Transfer.Messages, p.Verify.Messages, p.Apply.Messages, p.Activate.Messages)
	// Phases that state nothing would switch phases on to no visible end.
	empty := len(all) == 0 && p.Verify.For == 0 && p.Apply.For == 0
	return !empty && p.Verify.For >= 0 && p.Verify.For <= MaxApply && p.Apply.For >= 0 && p.Apply.For <= MaxApply &&
		len(all) <= maxTaskMessages && !slices.ContainsFunc(all, func(m string) bool { return !messageName.MatchString(m) })
}

// UpdateFetch says which transfer protocols a SimpleUpdate may name and how long fetching its image may take.
type UpdateFetch struct {
	Protocols []string      `yaml:"protocols"`
	Limit     time.Duration `yaml:"limit,omitempty"`
}

// UpdateTask says where a controller creates the Tasks of its updates, and what type they are.
type UpdateTask struct {
	Collection string `yaml:"collection,omitempty"`
	Type       string `yaml:"type,omitempty"`
}

// UpdateRefusal is one form an update is refused in: an immediate answer in the family's forms, or a Task that ends
// in an exception in a phase, with the messages it holds. Exactly one is given.
type UpdateRefusal struct {
	Now  *profile.Refusal `yaml:"now,omitempty"`
	Task *TaskRefusal     `yaml:"task,omitempty"`
}

// TaskRefusal is a Task that ends in an exception during Phase, holding Messages by their ids.
type TaskRefusal struct {
	Phase    string   `yaml:"phase"`
	Messages []string `yaml:"messages,omitempty"`
}

func (f *FirmwareUpdate) check() error {
	bad := errors.New("a firmware update of an image out of bounds, a task not at a path or of no type, " +
		"a refusal not well formed, a refusal named that is not stated, a fetch of protocols or a limit it cannot take, " +
		"or phases of a time or messages out of bounds")
	c, t := f.Task.Collection, f.Task.Type
	if f.MaxImage < 0 || f.MaxImage > MaxImage || !optional(c, atPath) || c != "" && !strings.HasPrefix(c, "/redfish/v1/") ||
		t != "" && !taskType.MatchString(t) || len(f.Refusals) > maxCapEntries {
		return bad
	}
	for n, r := range f.Refusals {
		if !name.MatchString(n) || len(n) > maxCapValue || !r.valid() {
			return bad
		}
	}
	for _, n := range []string{f.Mismatch, f.Busy, f.TooLarge, f.FetchFailed, f.Targets} {
		if _, stated := f.Refusals[n]; n != "" && !stated {
			return bad
		}
	}
	if f.FetchFailed != "" && f.Fetch == nil || f.Fetch != nil && !f.Fetch.valid() || f.Phases != nil && !f.Phases.valid() {
		return bad
	}
	if f.Lock != nil && (f.Phases == nil || len(f.Lock) == 0 || f.Refusals[f.Busy].Now == nil ||
		slices.ContainsFunc(f.Lock, func(w string) bool { return !slices.Contains(LockWords, w) }) ||
		len(slices.Compact(slices.Sorted(slices.Values(f.Lock)))) != len(f.Lock)) {
		return errors.New("a firmware update lock that is empty, names what it cannot lock or one twice, " +
			"or locks with no phases or no busy form that answers at once")
	}
	return nil
}

func (t SurfaceTrigger) valid(sessions bool) bool {
	return t.When != nil && slices.Contains(SurfaceStates, t.State) && t.When.valid(sessions) &&
		(t.For == nil || *t.For > 0 && *t.For <= MaxSurfaceFor && t.State != "restarting")
}

func (w *SurfaceWhen) valid(sessions bool) bool {
	inCount := func(n *int) bool { return *n >= 1 && *n <= maxSurfaceCount }
	if w.Connections != nil && sessions || w.Sessions != nil && !sessions {
		return false
	}
	if open := w.Open(); open != nil {
		return w.Requests == nil && w.Within == nil && inCount(open)
	}
	return w.Requests != nil && w.Within != nil && inCount(w.Requests) && *w.Within > 0 && *w.Within <= time.Hour
}

func (f *UpdateFetch) valid() bool {
	unread := func(p string) bool { return !slices.Contains(FetchProtocols, p) }
	return len(f.Protocols) > 0 && !slices.ContainsFunc(f.Protocols, unread) &&
		len(slices.Compact(slices.Sorted(slices.Values(f.Protocols)))) == len(f.Protocols) &&
		f.Limit >= 0 && f.Limit <= MaxFetchLimit
}

func (r UpdateRefusal) valid() bool {
	if (r.Now == nil) == (r.Task == nil) {
		return false
	}
	if n := r.Now; n != nil {
		return n.Status >= 100 && n.Status <= 599 && (n.Form == profile.Empty || n.Form == profile.Redfish) &&
			n.Location == "" && len(n.Message) <= maxCapValue
	}
	t := r.Task
	return slices.Contains(UpdatePhases, t.Phase) && len(t.Messages) <= maxTaskMessages &&
		!slices.ContainsFunc(t.Messages, func(m string) bool { return !messageName.MatchString(m) })
}

// The bounds on a set's capabilities: the entries of one list or map, and the bytes of one value.
const maxCapEntries, maxCapValue = 64, 512

var (
	// A capability's path and pointer are held to what any place of a roost is.
	atPath, atPointer = profile.IsPath, profile.IsPointer
	// storedKinds are the JSON kinds a stored pointer is kept at.
	storedKinds = []string{"boolean", "number", "string"}
	// The positions of the staged settings' switches; "" takes the first.
	livePatches = []string{"", "stage", "refuse"}
	copies      = []string{"", "delta", "full"}
	applyOns    = []string{"", "next-post", "immediate"}
	// unstored are the properties stored settings never keep: a resource's identity, and a password, which is
	// written and never read back.
	unstored = []string{"Id", "Name", "Description", "Password"}
	// notSettings are the collections whose members hold no settings: accounts and sessions.
	notSettings = []string{"/redfish/v1/AccountService/Accounts", "/redfish/v1/SessionService/Sessions"}
)

// Unstored says whether stored settings never keep the property at pointer: an annotation, an identity or a
// password.
func Unstored(pointer string) bool {
	tokens := strings.Split(pointer, "/")
	return strings.Contains(pointer, "@") || slices.Contains(unstored, tokens[len(tokens)-1])
}

// NotSettings says whether path is an account or a session, or a collection of them, which hold no settings.
func NotSettings(path string) bool {
	return slices.ContainsFunc(notSettings, func(c string) bool { return path == c || strings.HasPrefix(path, c+"/") })
}

func value(v string) bool { return v != "" && len(v) <= maxCapValue }

func values(vs []string) bool {
	return len(vs) <= maxCapEntries && !slices.ContainsFunc(vs, func(v string) bool { return !value(v) })
}

func optional(p string, ok func(string) bool) bool { return p == "" || ok(p) }

// The words of a log model: what a full log does, the entry types and severities an entry takes, the directions of an
// event, and the events of a controller's own that append an entry.
var (
	LogFull       = []string{"wrap", "stop"}
	LogEntryTypes = []string{"Event", "SEL", "Oem"}
	LogSeverities = []string{"OK", "Warning", "Critical"}
	LogDirections = []string{"assert", "deassert"}
	LogEvents     = []string{"controller-reset", LogCleared}
)

// LogCleared is the event of a log that a client cleared, which appends to that log alone.
const LogCleared = "log-cleared"

// The bounds on a log model: the entries a log holds, the logs of a set, the triggers of an entry and the arguments of its
// message.
const (
	MaxLogCapacity = 4096
	MaxLogs        = 8
	maxTriggers    = 8
	maxMessageArgs = 8
)

// eventData is an event's data as the SEL holds it: one to three bytes, in hex.
var eventData = regexp.MustCompile(`^([0-9A-Fa-f]{2}){1,3}$`)

// EventLog is the model of the controller's logs, each by a name of its own in Logs. A log not named is served as
// captured and never grows.
type EventLog struct {
	// Logs are the logs modelled, by a name of their own, from 1 to 8; an operator's act names a log by it.
	Logs map[string]LogModel `yaml:"logs"`
}

// LogModel is one log: the LogService at Service, whose captured entries it starts with, oldest first. It appends the
// entry of Entries whose triggers match each event of the machine, in the order of their names, dated by the controller's
// clock; an operator's act appends one by its name. It holds at most Capacity entries, from 1 to 4096: when full a log
// that wraps drops its oldest, and one that stops appends nothing more. With FirmwareClears a change of the
// controller's own firmware empties it, and its ids start again. Type is the OData type of the entries it appends,
// #LogEntry.v1_15_0.LogEntry where not given.
type LogModel struct {
	// Service is the path of the LogService the log is.
	Service string `yaml:"service"`
	// Capacity is the most entries it holds, from 1 to 4096.
	Capacity int `yaml:"capacity"`
	// Full is what it does when full: `wrap` drops its oldest entry, `stop` appends nothing more.
	Full string `yaml:"full"`
	// FirmwareClears empties it, its ids starting again, when the controller's own firmware changes.
	FirmwareClears bool `yaml:"firmwareClears,omitempty"`
	// Type is the OData type of the entries it appends, `#LogEntry.v1_15_0.LogEntry` where not given.
	Type string `yaml:"type,omitempty"`
	// Entries are the entries it appends, by a name of their own, at most 64; where several match one event, they
	// append in the order of their names.
	Entries map[string]LogEntry `yaml:"entries"`
}

// LogEntry is one entry a log appends, as its EntryType, Severity, Message, MessageId and MessageArgs, and the Event
// fields an entry of the SEL carries, where given. It appends at each event On names; with none, only by an operator's
// act.
type LogEntry struct {
	// On are the events that append it, at most 8; with none, only an operator's act does.
	On []LogTrigger `yaml:"on,omitempty"`
	// EntryType is the entry's type: `SEL`, `Oem`, or the generic event entry's.
	EntryType string `yaml:"entryType"`
	// Severity is the entry's severity: `OK`, `Warning` or `Critical`.
	Severity string `yaml:"severity"`
	// Message is the text of its message.
	Message string `yaml:"message"`
	// MessageID is its MessageId, where given.
	MessageID string `yaml:"messageId,omitempty"`
	// MessageArgs are the arguments of its message, at most 8.
	MessageArgs []string `yaml:"messageArgs,omitempty"`
	// Event is the event a SEL entry records, where given.
	Event *LogEvent `yaml:"event,omitempty"`
}

// LogEvent is the event an entry records, as a SEL record holds it: the Generator that raised it, the SensorType and
// SensorNumber it is of, its EventType, from 0 to 255, and its Direction, assert or deassert, and its Data, one to three
// bytes in hex.
type LogEvent struct {
	// Generator is the GeneratorId of what raised it.
	Generator string `yaml:"generator"`
	// SensorType is the type of the sensor it is of.
	SensorType string `yaml:"sensorType"`
	// SensorNumber is the number of its sensor, from 0 to 255.
	SensorNumber int `yaml:"sensorNumber"`
	// EventType is its event type, from 0 to 255.
	EventType int `yaml:"eventType"`
	// Direction is `assert` or `deassert`.
	Direction string `yaml:"direction"`
	// Data is its event data, one to three bytes in hex.
	Data string `yaml:"data"`
}

// LogTrigger is one event that appends an entry: a machine Key taking the value To, any value where To is not given,
// or going where Gone is set; or an Event of the controller's own.
type LogTrigger struct {
	// Key is the machine key whose change appends the entry, such as `host.power`, or `f:board.absent` for a fault.
	Key string `yaml:"key,omitempty"`
	// To is the value Key takes that appends it; any value where not given.
	To string `yaml:"to,omitempty"`
	// Gone appends it as Key goes, in place of To.
	Gone bool `yaml:"gone,omitempty"`
	// Event is an event of the controller's own in place of Key: `controller-reset`, or `log-cleared`, a client's clear of
	// the log the entry is of.
	Event string `yaml:"event,omitempty"`
}

func (l *EventLog) check() error {
	if len(l.Logs) == 0 || len(l.Logs) > MaxLogs {
		return errors.New("an event log of no log, or of more logs than a controller holds")
	}
	services := map[string]bool{}
	for n, m := range l.Logs {
		if !name.MatchString(n) || len(n) > maxCapValue || !m.valid() {
			return errors.New("a log of no name, not at a path, of a capacity or a full log out of bounds, " +
				"of no type, or with an entry not well formed")
		}
		if services[m.Service] {
			return errors.New("two logs at one log service")
		}
		services[m.Service] = true
	}
	return nil
}

func (m LogModel) valid() bool {
	if !atPath(m.Service) || m.Capacity < 1 || m.Capacity > MaxLogCapacity || !slices.Contains(LogFull, m.Full) ||
		m.Type != "" && !taskType.MatchString(m.Type) || len(m.Entries) == 0 || len(m.Entries) > maxCapEntries {
		return false
	}
	for n, e := range m.Entries {
		if !name.MatchString(n) || len(n) > maxCapValue || !e.valid() {
			return false
		}
	}
	return true
}

func (e LogEntry) valid() bool {
	if !slices.Contains(LogEntryTypes, e.EntryType) || !slices.Contains(LogSeverities, e.Severity) || !value(e.Message) ||
		e.MessageID != "" && !messageName.MatchString(e.MessageID) || len(e.MessageArgs) > maxMessageArgs ||
		!values(e.MessageArgs) || len(e.On) > maxTriggers || e.Event != nil && !e.Event.valid() {
		return false
	}
	return !slices.ContainsFunc(e.On, func(t LogTrigger) bool { return !t.valid() })
}

func (v *LogEvent) valid() bool {
	return value(v.Generator) && value(v.SensorType) && v.SensorNumber >= 0 && v.SensorNumber <= 255 &&
		v.EventType >= 0 && v.EventType <= 255 && slices.Contains(LogDirections, v.Direction) && eventData.MatchString(v.Data)
}

func (t LogTrigger) valid() bool {
	if t.Event != "" {
		return t.Key == "" && t.To == "" && !t.Gone && slices.Contains(LogEvents, t.Event)
	}
	return value(t.Key) && len(t.To) <= maxCapValue && (!t.Gone || t.To == "")
}

// The bounds on an event service: the subscriptions and the streams it holds at once, and how long a push may wait.
const (
	maxSubscriptions = 64
	maxStreams       = 16
	maxPushTimeout   = 5 * time.Minute
)

// CertificateReplace takes the certificate service's ReplaceCertificate action, at the target the captured service
// advertises, for the captured certificate at Certificate, the one the Redfish service presents, which its
// CertificateUri must name: a CertificateString holding a PEM certificate and its private key, which must match, an
// RSA key of 2048 to 8192 bits, or an ECDSA key on P-256, P-384 or P-521, or an Ed25519 key, in a leaf whose key
// usage, where stated, signs; every certificate after it must parse, with an RSA key of at most 8192 bits. No refusal
// of the action, or of a write to the certificate, quotes a value. The certificate is read back at Certificate and
// presented to each new connection; a connection already open keeps its own, and a session from before the change is
// not resumed. The replacement survives a reset
// and is kept in snapshots, key included; a factory default restores the captured certificate, and the node's own
// certificate is presented again. Like any stored value, a replacement refuses a move to a level whose set does not
// replace that certificate, until a factory default clears it.
type CertificateReplace struct {
	// Certificate is the path of the captured certificate the service presents; `{manager}` or `{system}` may start it.
	Certificate string `yaml:"certificate"`
}

func (c *CertificateReplace) check() error {
	if !atPath(c.Certificate) {
		return errors.New("a certificate replacement of a certificate at no path")
	}
	return nil
}

// EventService sends each entry an event log appends as an event: by push to each destination subscribed in the
// subscriptions its captured event service links, and to each client of its captured server-sent event stream. The
// service is the one the service root links, or the one at Service, where the controller's own is elsewhere, as a
// relayed controller's is. It holds at most Subscriptions subscriptions, from 1 to 64, and Streams streams, from 1 to
// 16, at once; a push that fails is tried again as the captured service states it, and each waits at most Timeout, over
// zero and at most 5m of node time, for its answer.
type EventService struct {
	// Service is the path of the event service, where the controller's own is not the one the service root links.
	Service string `yaml:"service"`
	// Subscriptions is the most subscriptions it holds at once, from 1 to 64.
	Subscriptions int `yaml:"subscriptions"`
	// Streams is the most stream clients it serves at once, from 1 to 16.
	Streams int `yaml:"streams"`
	// Timeout is how long a push waits for its answer: over zero and at most 5m of node time.
	Timeout time.Duration `yaml:"timeout"`
}

func (s *EventService) check() error {
	if s.Service != "" && !atPath(s.Service) || s.Subscriptions < 1 || s.Subscriptions > maxSubscriptions ||
		s.Streams < 1 || s.Streams > maxStreams || s.Timeout <= 0 || s.Timeout > maxPushTimeout {
		return errors.New("an event service not at a path, or of subscriptions, streams or a push timeout out of bounds")
	}
	return nil
}
