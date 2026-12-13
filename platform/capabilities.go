// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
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
	// PasswordKeepsSessions leaves an account's sessions in place when its password changes, for a machine
	// characterised that way; without it a change ends them.
	PasswordKeepsSessions *PasswordKeepsSessions `yaml:"password-keeps-sessions"`
	// Desync makes the controller report state out of step with the machine's, for the effects it names.
	Desync *Desync `yaml:"desync"`
	// SurfaceLife gives each surface of the exposing controller a life of its own.
	SurfaceLife *SurfaceLife `yaml:"surface-life"`
	// FirmwareUpdate takes a firmware image pushed to the update service.
	FirmwareUpdate *FirmwareUpdate `yaml:"firmware-update"`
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
)

// ResetActs lists every ResetAct.
var ResetActs = []ResetAct{ActOn, ActOff, ActShutdown, ActRestart, ActNMI, ActButton, ActHostReset, ActDCCycle}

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

// BootOverride takes the system's boot override and next boot; the lists are the values it takes, the defaults
// where not given.
type BootOverride struct {
	Modes       []string `yaml:"modes"`
	Enablements []string `yaml:"enablements"`
}

func (o *BootOverride) check() error {
	if !values(o.Modes) || !values(o.Enablements) {
		return errors.New("a boot override list out of bounds")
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
// object shows the changes alone or every setting, and ApplyOn whether they apply at the next POST or at once.
type StagedSettings struct {
	Resource   string `yaml:"resource"`
	Attributes string `yaml:"attributes"`
	Object     string `yaml:"object"`
	LivePatch  string `yaml:"livePatch"`
	Copy       string `yaml:"copy"`
	ApplyOn    string `yaml:"applyOn"`
	// Enumerations are the values each BIOS attribute takes where it is an enumeration, by the attribute's name.
	Enumerations map[string][]string `yaml:"enumerations,omitempty"`
}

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
	for name, vals := range s.Enumerations {
		if name == "" || strings.Contains(name, "/") || len(vals) == 0 || len(vals) > maxValues ||
			slices.Contains(vals, "") || len(slices.Compact(slices.Sorted(slices.Values(vals)))) != len(vals) {
			return errors.New("an enumerated attribute with no name, no values, an empty value or one given twice")
		}
	}
	return nil
}

// StoredSettings keeps writes in the configuration store: every property of each resource but its annotations and
// identity, and each pointer wherever a captured body holds a value of its kind there.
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

// PasswordKeepsSessions takes no parameters.
type PasswordKeepsSessions struct{}

func (*PasswordKeepsSessions) check() error { return nil }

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
// by its protocol; Redfish is the only one.
type SurfaceLife struct {
	// Redfish is the life of the controller's Redfish service.
	Redfish *Surface `yaml:"redfish"`
}

func (s *SurfaceLife) check() error {
	if s.Redfish == nil {
		return errors.New("a surface life of no surface")
	}
	return s.Redfish.check()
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

// SurfaceWhen is the load that fires a trigger: exactly one of Requests with Within, or Connections, each written and not zero.
type SurfaceWhen struct {
	// Requests fires on the request that makes more than this many within the trailing Within of node time: from 1 to
	// 65536.
	Requests *int `yaml:"requests,omitempty"`
	// Within is the window of Requests: over zero and at most an hour.
	Within *time.Duration `yaml:"within,omitempty"`
	// Connections fires when an accepted connection makes more than this many open at once: from 1 to 65536, and below
	// the connection cap of the controller's family.
	Connections *int `yaml:"connections,omitempty"`
}

func (s *Surface) check() error {
	if s.Restart <= 0 || s.Restart > maxSurfaceRestart || len(s.Triggers) > maxSurfaceTriggers ||
		slices.ContainsFunc(s.Triggers, func(t SurfaceTrigger) bool { return !t.valid() }) {
		return errors.New("a surface with no restart, or one out of bounds, or a trigger not well formed")
	}
	return nil
}

// UpdatePhases are the phases an update runs in, which a refusal that ends a Task names.
var UpdatePhases = []string{"transfer", "verify", "apply", "activate"}

// The bounds on an update service: the image it takes, and the messages a refusal holds.
const (
	DefaultMaxImage = 256 << 20
	MaxImage        = 4 << 30
	maxTaskMessages = 8
)

// The bounds on the fetch of a SimpleUpdate: how long it may take where a set says nothing, and at most, and the
// protocols it may read.
const (
	DefaultFetchLimit = 2 * time.Minute
	MaxFetchLimit     = 30 * time.Minute
)

// FetchProtocols are the transfer protocols a fetch may read.
var FetchProtocols = []string{"HTTP", "HTTPS"}

// DefaultTaskCollection is where Tasks are created where a set names no other.
const DefaultTaskCollection = "/redfish/v1/TaskService/Tasks"

// DefaultTaskType is the OData type of a Task where a set names no other.
const DefaultTaskType = "#Task.v1_4_3.Task"

var (
	taskType    = regexp.MustCompile(`^#[A-Za-z]+\.v[0-9]+_[0-9]+_[0-9]+\.[A-Za-z]+$`)
	messageName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._]{0,127}$`)
)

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
	for _, n := range []string{f.Mismatch, f.Busy, f.TooLarge, f.FetchFailed} {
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

func (t SurfaceTrigger) valid() bool {
	return t.When != nil && slices.Contains(SurfaceStates, t.State) && t.When.valid() &&
		(t.For == nil || *t.For > 0 && *t.For <= MaxSurfaceFor && t.State != "restarting")
}

func (w *SurfaceWhen) valid() bool {
	inCount := func(n *int) bool { return *n >= 1 && *n <= maxSurfaceCount }
	if w.Connections != nil {
		return w.Requests == nil && w.Within == nil && inCount(w.Connections)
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
	// capPath is a capability's path: absolute under the service root, or under the system or the manager.
	capPath = regexp.MustCompile(`^(/redfish/v1|\{system\}|\{manager\})(/[A-Za-z0-9._~%!$&'()*+,;=:@-]+)*$`)
	// capPointer is a JSON Pointer to one property, below the body's root.
	capPointer = regexp.MustCompile(`^(/([^~/]|~[01])+)+$`)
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

func atPath(p string) bool {
	segments := strings.Split(p, "/")
	return len(p) <= maxCapValue && capPath.MatchString(p) && !slices.Contains(segments, "..") &&
		!slices.Contains(segments, ".")
}

func atPointer(p string) bool { return len(p) <= maxCapValue && capPointer.MatchString(p) }

func optional(p string, ok func(string) bool) bool { return p == "" || ok(p) }
