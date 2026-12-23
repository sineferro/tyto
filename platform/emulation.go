// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// Emulation is the file that says how a controller's own firmware image is run in an emulator: one recipe for each
// firmware level it holds for. It states what the emulator is given; whether an image boots by it only a run can tell.
type Emulation struct {
	Header  `yaml:",inline"`
	Recipes []Recipe `yaml:"recipes"`
}

// For is the recipe that holds for level: the one that lists it, else the one that lists no level.
func (e *Emulation) For(level string) (*Recipe, bool) {
	i := e.at(level)
	if i < 0 {
		return nil, false
	}
	return &e.Recipes[i], true
}

// at is the place of the recipe that holds for level, or -1.
func (e *Emulation) at(level string) int {
	open := -1
	for i, r := range e.Recipes {
		if len(r.Levels) == 0 {
			open = i
		} else if slices.Contains(r.Levels, level) {
			return i
		}
	}
	return open
}

// Recipe is how one controller is run at the levels it holds for. Levels left out means every level of the controller.
type Recipe struct {
	Levels      []string         `yaml:"levels,omitempty"`
	Images      []RecipeImage    `yaml:"images,omitempty"`
	Machine     RecipeMachine    `yaml:"machine"`
	Globals     map[string]Value `yaml:"globals,omitempty"`
	Devices     []RecipeDevice   `yaml:"devices,omitempty"`
	Storage     []RecipeStorage  `yaml:"storage"`
	Environment *RecipeEnv       `yaml:"environment,omitempty"`
	Network     []RecipePort     `yaml:"network"`
	Links       []RecipeLink     `yaml:"links,omitempty"`
	Lines       map[string]Line  `yaml:"lines,omitempty"`
	LineOrder   []string         `yaml:"-"` // the keys of Lines in the order the file gives them
	KCS         int              `yaml:"kcs,omitempty"`
	SSIF        *RecipeSSIF      `yaml:"ssif,omitempty"`
	Console     string           `yaml:"console,omitempty"`
	I2C         []RecipeI2C      `yaml:"i2c,omitempty"`
	Clock       *RecipeClock     `yaml:"clock,omitempty"`
	Ready       RecipeReady      `yaml:"ready,omitempty"`
	USB         *RecipeUSB       `yaml:"usb,omitempty"`
}

// RecipeUSB is the firmware's virtual USB hub, by its QOM path, the emulator's device that joins the hub to the controller
// it is exported on, and how many ports of it are exported toward the host.
type RecipeUSB struct {
	Hub    string `yaml:"hub"`
	Driver string `yaml:"driver"`
	Ports  int    `yaml:"ports"`
}

// RecipeClock is where the controller keeps its date: the layout of its real-time clock's registers, and their address.
type RecipeClock struct {
	RTC string `yaml:"rtc"`
	At  uint32 `yaml:"at"`
}

// RecipeImage is an image a recipe was tried with, by the SHA-256 of its bytes.
type RecipeImage struct {
	SHA256 string `yaml:"sha256"`
}

// RecipeMachine is the emulated machine: its type, its options and its memory.
type RecipeMachine struct {
	Type    string           `yaml:"type"`
	Options map[string]Value `yaml:"options,omitempty"`
	Memory  Size             `yaml:"memory,omitempty"`
}

// RecipeDevice is a device added to the emulated machine, at an address of its bus where it has one.
type RecipeDevice struct {
	Driver  string           `yaml:"driver"`
	Bus     string           `yaml:"bus"`
	Address int              `yaml:"address,omitempty"`
	Options map[string]Value `yaml:"options,omitempty"`
}

// The kinds of storage a recipe gives.
const (
	StorageFlash = "flash"
	StorageEMMC  = "emmc"
)

// RecipeStorage is one drive: its kind, the emulator's index of it on its interface (the next free where left out, set once
// the file is checked; an eMMC from 2), its size, and the pieces of the image copied into it, the rest left blank.
type RecipeStorage struct {
	As     string        `yaml:"as"`
	Index  *int          `yaml:"index,omitempty"`
	Size   Size          `yaml:"size"`
	Pieces []RecipePiece `yaml:"pieces,omitempty"`
	Holds  *RecipeHolds  `yaml:"holds,omitempty"`
}

// RecipeHolds says that a flash is a part's own, and holds its firmware as an image of the Format: the host's flash, which
// the controller writes and the part reads. It is built to hold the version active in the machine, and is never built again.
type RecipeHolds struct {
	Component string `yaml:"component"`
	Firmware  string `yaml:"firmware"`
	Format    string `yaml:"format"`
}

// ffsBlock is the block of the image that is built: a held flash takes at least three of them, and whole ones.
const ffsBlock = 4 << 10

// FormatFFS is the one format of a held flash: an image partitioned by an FFS table.
const FormatFFS = "ffs"

// RecipePiece is a part of the image: Length bytes from From (all that follows From where 0), copied to At.
type RecipePiece struct {
	At     Size `yaml:"at"`
	From   Size `yaml:"from,omitempty"`
	Length Size `yaml:"length,omitempty"`
}

// RecipeEnv is the boot environment kept in the boot flash: where, how large, and the variables the file sets, in order.
// Replace has a region that holds no readable environment written over, and Defaults are what the variables are set over
// where the region is written from nothing.
type RecipeEnv struct {
	At       Size            `yaml:"at"`
	Size     Size            `yaml:"size"`
	Replace  bool            `yaml:"replace,omitempty"`
	Defaults *RecipeDefaults `yaml:"defaults,omitempty"`
	Set      EnvSet          `yaml:"set"`
}

// RecipeDefaults is where the image holds its boot loader's built-in variables: each name=value and a zero byte, an empty one
// to end them.
type RecipeDefaults struct {
	At   Size `yaml:"at"`
	Size Size `yaml:"size"`
}

// EnvSet is the variables of an environment, in the order the file gives them.
type EnvSet []EnvVar

// EnvVar is one variable.
type EnvVar struct {
	Name  string
	Value EnvValue
}

// EnvValue is a variable's value: a text, or the address of a port of the recipe's network (MAC is then its name).
type EnvValue struct {
	Text string
	MAC  string
}

// RecipePort is a network port, given to the emulator's network cards in the order listed; Serves marks the port the
// controller's Redfish service is forwarded to.
type RecipePort struct {
	Port   string `yaml:"port"`
	Serves bool   `yaml:"serves,omitempty"`
}

// RecipeLink is a link to another controller of the topology: a device of the emulator on a bus, and the network behind it.
type RecipeLink struct {
	To      string           `yaml:"to"`
	As      string           `yaml:"as"`
	Bus     string           `yaml:"bus"`
	Options map[string]Value `yaml:"options,omitempty"`
	Net     string           `yaml:"net"`
	Peer    string           `yaml:"peer"`
	// Port is the port of the peer that the link reaches, 80 where left out.
	Port int `yaml:"port,omitempty"`
}

// Line is a signal line of the controller, by the pin it is on, which level is its active one, an optional note, and how long
// it waits to change: after the line set before it in the same change, or after the change where it is the first. Mode is
// for the power line alone: left out, the firmware's assertion is a press of a button, and LineLevel has the line a level
// that the computer's power follows.
type Line struct {
	Pin    string    `yaml:"pin"`
	Active string    `yaml:"active"`
	Name   string    `yaml:"name,omitempty"`
	Delay  LineDelay `yaml:"delay,omitempty"`
	Mode   string    `yaml:"mode,omitempty"`
}

// LineLevel is the one mode a line may state.
const LineLevel = "level"

// LineDelay is how long a line waits before it is asserted, and before it is released.
type LineDelay struct {
	Assert   time.Duration `yaml:"assert,omitempty"`
	Deassert time.Duration `yaml:"deassert,omitempty"`
}

// LineKeys is the keys of Lines in the order the file gives them; those it does not give, as in a recipe a program built, follow
// in the order of their names.
func (r *Recipe) LineKeys() []string {
	keys := slices.Sorted(maps.Keys(r.Lines))
	at := func(k string) int {
		if i := slices.Index(r.LineOrder, k); i >= 0 {
			return i
		}
		return len(r.LineOrder)
	}
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(at(a), at(b)) })
	return keys
}

// The kinds of part a recipe puts on a bus.
const (
	PartSensor = "sensor"
	PartEEPROM = "eeprom"
	PartCPLD   = "cpld"
	PartClock  = "clock"
	PartPMBus  = "pmbus"
	PartPLDM   = "pldm"
	// PartCPLDConfig also answers three addresses up, where a write resets it.
	PartCPLDConfig = "cpld-config"
)

// RecipeI2C is a part that tyto plays on a bus of the board, at an address of it. Its kind says which of the other keys it
// takes: a sensor of the LM75 kind reads a signal; an EEPROM of the 24C kind, of Size bytes, holds the FRU device of that id
// in the controller's IPMI; a CPLD is a file of registers, each reading one fact of the machine; a clock is the real-time
// clock chip Chip, which tells the controller's time; a pmbus is the power part Chip of the component Of, which reads the
// signals of Signals; a pldm part is a firmware device over MCTP, which writes to the controller at Controller and updates
// Firmware of the part Of, which the controller must flash; a CPLD's configuration port is that of the chip Chip, whose
// design is the Firmware of the part Of. A register file with an Of answers only while that part's configuration port holds
// a design. Mux puts any of them behind a multiplexer of the bus.
type RecipeI2C struct {
	Bus       string           `yaml:"bus"`
	Address   int              `yaml:"address"`
	Kind      string           `yaml:"kind"`
	Signal    string           `yaml:"signal,omitempty"`
	Size      Size             `yaml:"size,omitempty"`
	FRU       *uint8           `yaml:"fru,omitempty"`
	Registers []RecipeRegister `yaml:"registers,omitempty"`
	Chip      string           `yaml:"chip,omitempty"`
	Of        string           `yaml:"of,omitempty"`
	// Signals names the signal each reading of a PMBus part takes, keyed vin, vout, iout, pin and temp.
	Signals map[string]string `yaml:"signals,omitempty"`
	Shunt   int               `yaml:"shunt,omitempty"`
	Mux     *RecipeMux        `yaml:"mux,omitempty"`

	// The keys of a PLDM firmware device: the address of the controller it writes to, the firmware of Of it updates, and the
	// enterprise number, UUID and component identifier it tells of itself.
	Controller int    `yaml:"controller,omitempty"`
	Firmware   string `yaml:"firmware,omitempty"`
	IANA       uint32 `yaml:"iana,omitempty"`
	UUID       string `yaml:"uuid,omitempty"`
	Component  uint16 `yaml:"component,omitempty"`
}

// RecipeMux is a multiplexer of the board's between a part and its bus: the address of the multiplexer on the bus, and the
// channel the part is on.
type RecipeMux struct {
	Address int  `yaml:"address"`
	Channel *int `yaml:"channel"`
}

// RecipeSSIF is where the firmware takes IPMI over SMBus as a target: the board's bus it is on, and its address there.
type RecipeSSIF struct {
	Bus     string `yaml:"bus"`
	Address int    `yaml:"address"`
}

// The facts a register reads.
const (
	ReadsPresence = "presence"
	ReadsPower    = "power"
	ReadsVersion  = "version"
)

// RecipeRegister is a register of a CPLD and what its byte is: 1 where the part Of is there; 1 where the part or computer Of has
// power and 0 where it has not; or the Field-th number of the version of the Firmware active in the part Of, counted from 0, and
// 0 where the version has no such number or it is over 255.
type RecipeRegister struct {
	At       int    `yaml:"at"`
	Reads    string `yaml:"reads"`
	Of       string `yaml:"of"`
	Firmware string `yaml:"firmware,omitempty"`
	Field    int    `yaml:"field,omitempty"`
}

// RecipeReady is how long a start may take to answer before it is told as not ready.
type RecipeReady struct {
	Within time.Duration `yaml:"within,omitempty"`
}

// Size is a number of bytes, written as a whole number (decimal or hex) or as a whole number of KiB, MiB or GiB.
type Size int64

var errSize = errors.New("a size that is no whole number of bytes, KiB, MiB or GiB")

// UnmarshalYAML reads a Size.
func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	switch v := v.(type) {
	case int:
		// As every number of a roost is: 010 would be 8.
		if _, ok := yamlread.Whole(n); !ok {
			return errSize
		}
		*s = Size(v)
		return nil
	case string:
		for suffix, unit := range map[string]int64{"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30} {
			if num, ok := strings.CutSuffix(v, suffix); ok {
				k, err := strconv.ParseInt(num, 10, 64)
				// Bounded on both sides before the product, which would wrap a large negative round to a size.
				if err != nil || k < 1 || k > 1<<62/unit {
					return errSize
				}
				*s = Size(k * unit)
				return nil
			}
		}
	}
	return errSize
}

// Value is a value handed to the emulator by name: a bool is "on" or "off", a whole number its digits, a text itself.
type Value string

var errValue = errors.New("a value that is no bool, whole number or text")

// UnmarshalYAML reads a Value.
func (x *Value) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	switch v := v.(type) {
	case bool:
		*x = "off"
		if v {
			*x = "on"
		}
	case int:
		if _, ok := yamlread.Whole(n); !ok {
			return errValue
		}
		*x = Value(strconv.Itoa(v))
	case string:
		*x = Value(v)
	default:
		return errValue
	}
	return nil
}

var errEnvValue = errors.New("a variable that is no text and no address of a port")

// UnmarshalYAML reads an EnvValue.
func (v *EnvValue) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		var m struct {
			MAC string `yaml:"mac"`
		}
		if err := n.Decode(&m); err != nil || m.MAC == "" {
			return errEnvValue
		}
		*v = EnvValue{MAC: m.MAC}
		return nil
	}
	var text string
	if n.Kind != yaml.ScalarNode || n.Decode(&text) != nil {
		return errEnvValue
	}
	*v = EnvValue{Text: text}
	return nil
}

// UnmarshalYAML reads an EnvSet, keeping the order of the file.
func (e *EnvSet) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errEnvValue
	}
	out := make(EnvSet, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		var v EnvValue
		if err := n.Content[i+1].Decode(&v); err != nil {
			return err
		}
		out = append(out, EnvVar{Name: n.Content[i].Value, Value: v})
	}
	*e = out
	return nil
}

// MaxWritten is the most that building a recipe's drives may write in all. A check holds the recipe's flashes to it; what
// an eMMC's pieces write is known only as its drive is built.
const MaxWritten Size = 16 << 30

const (
	maxMemory       = 8 << 30
	maxFlash        = 4 << 30
	maxEMMC         = 64 << 30 // no smaller than any image, as an image may be an eMMC's
	maxEnvironment  = 1 << 20
	maxIndex        = 15
	maxReady        = 30 * time.Minute
	maxUSBPorts     = 7 // the ports of the firmware's virtual hub
	maxHub          = 128
	defaultReady    = 3 * time.Minute
	defaultLinkPort = 80
	bmcController   = "bmc"
	macText         = "aa:bb:cc:dd:ee:ff"
	whyOpens        = "opens a file, socket or program of the host"
	// maxLineDelay bounds a line's delay: a board's gap between its power lines falls well inside a firmware's power-good
	// watchdog, which is about a second.
	maxLineDelay = time.Second
)

var (
	// What opens a file, socket or program of the host, or names a backend of the emulator's that may, by the name the
	// emulator would be handed: an option key or a global's property, a device driver, a driver's prefix, or a device that
	// takes a character device. The names are those of the emulator's version that tyto is tried with.
	opensKeys = nameSet(`chardev netdev drive file filename path script downscript fd fds vhostfd vhostfds sock socket host
		hostfwd guestfwd smb tftp bootfile dumpdtb dtb kernel initrd append firmware bios memory-backend memdev mem-path share
		logfile romfile pflash0 pflash1 sdrfile frudatafile cdat pcap pcapfile jsonfile vpd-file evdev hidraw shim rootdir
		sysfsdev serial0 audiodev accel spdm-port ebpf-rss-fds lsa pmrdev persistent-memdev volatile-memdev volatile-dc-memdev`)
	opensDrivers = nameSet(`loader guest-loader isa-serial pci-serial pci-serial-2x pci-serial-4x usb-serial usb-braille
		virtserialport virtconsole ipmi-bmc-extern i2c-extern i2c-extern-controller usb-redir-export usb-mtp u2f-passthru
		ipoctal232 tpci200 rocker`)
	opensPrefixes = strings.Fields(`vfio vhost ivshmem virtio-9p usb-host usb-redir xen tpm- ccid- virtio-input-host uefi-vars`)
	// Keys of these shapes name a character device or a file, whatever device has them.
	opensShape = regexp.MustCompile(`^(chardev[0-9]*|pcap.*|.*file)$`)

	lineKeys = strings.Fields(`power-out reset-out nmi-out standby-good power-good host-ready post-complete power-button
		reset-button nmi-button id-button sio-power-good sio-s5 sio-on-control`)
	undelayed = nameSet(`power-out reset-out nmi-out power-button reset-button nmi-button id-button`)

	passName    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	passValue   = regexp.MustCompile(`^[A-Za-z0-9._:+-]{1,64}$`)
	imageDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pin         = regexp.MustCompile(`^gpio([A-Z]|A[A-C])[0-7]$`)
	console     = regexp.MustCompile(`^ttyS([0-9]|1[0-5])$`)
	// A path of the emulator's object tree, which no part of steps up; it names a device of the board and opens nothing.
	hubPath = regexp.MustCompile(`^/machine(/[A-Za-z0-9_:+-][A-Za-z0-9._:+-]*)+$`)
	uuid    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	pointer = strings.NewReplacer("~", "~0", "/", "~1")
)

func nameSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// opensHost says whether a name, with its underscores read as the emulator reads them, is a key that opensKeys holds or
// opensShape matches (any dotted part of it), or a driver that opensDrivers holds or that starts with one of opensPrefixes.
func opensHost(name string, drivers bool) bool {
	name = strings.ReplaceAll(name, "_", "-")
	if !drivers {
		return slices.ContainsFunc(strings.Split(name, "."), func(w string) bool {
			return opensKeys[w] || opensShape.MatchString(w)
		})
	}
	return opensDrivers[name] || slices.ContainsFunc(opensPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

func printable(s string) bool {
	return !slices.ContainsFunc([]byte(s), func(b byte) bool { return b < 0x20 || b > 0x7e })
}

// lineOrder notes the order the file gives each recipe's lines in.
func (e *Emulation) lineOrder(doc *yaml.Node) {
	recipes := below(doc, "recipes")
	for i := range e.Recipes {
		lines := below(recipes.Content[i], "lines")
		if lines == nil {
			continue
		}
		for j := 0; j < len(lines.Content); j += 2 {
			e.Recipes[i].LineOrder = append(e.Recipes[i].LineOrder, lines.Content[j].Value)
		}
	}
}

// defaultReady is the readiness bound of each recipe that does not state one, and the port of each of its links that does
// not; a bound or a port stated as nothing is left to refuse.
func (e *Emulation) defaultReady(doc *yaml.Node) {
	recipes := below(doc, "recipes")
	for i := range e.Recipes {
		if below(recipes.Content[i], "ready", "within") == nil {
			e.Recipes[i].Ready.Within = defaultReady
		}
		if links := below(recipes.Content[i], "links"); links != nil {
			for j := range e.Recipes[i].Links {
				if below(links.Content[j], "port") == nil {
					e.Recipes[i].Links[j].Port = defaultLinkPort
				}
			}
		}
	}
}

// emulationFault finds where the decoder refused doc, as a place and fixed words for why; a place of "" if it cannot.
func emulationFault(doc *yaml.Node) (string, error) {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	if at := unknownKey(reflect.TypeFor[Emulation](), root, ""); at != "" {
		return at, yamlread.ErrUnknownField
	}
	return misplaced(reflect.TypeFor[Emulation](), root, "")
}

// unknownKey finds the first mapping below n, a t, that has a key t has no field for, and returns its place.
func unknownKey(t reflect.Type, n *yaml.Node, at string) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if p := reflect.PointerTo(t); p.Implements(selfRead) || p.Implements(textRead) {
		return ""
	}
	switch {
	case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode:
		for i, c := range n.Content {
			if where := unknownKey(t.Elem(), c, at+"/"+strconv.Itoa(i)); where != "" {
				return where
			}
		}
	case t.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			if where := unknownKey(t.Elem(), n.Content[i], at); where != "" {
				return where
			}
		}
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		fields := map[string]reflect.Type{}
		fieldTypes(t, fields)
		for i := 0; i+1 < len(n.Content); i += 2 {
			ft, ok := fields[n.Content[i].Value]
			if !ok {
				return cmp.Or(at, "/")
			}
			if where := unknownKey(ft, n.Content[i+1], at+"/"+n.Content[i].Value); where != "" {
				return where
			}
		}
	}
	return ""
}

// fieldTypes lists the type of each key a struct reads, those of its inline fields among them.
func fieldTypes(t reflect.Type, into map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		key, options, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if options == "inline" {
			fieldTypes(f.Type, into)
			continue
		}
		into[key] = f.Type
	}
}

// emuCheck holds one file to its rules, in the controller of the topology it is for.
type emuCheck struct {
	file        string
	controller  string
	controllers map[string]Controller
	levels      []string
	hw          *Hardware
}

func (c emuCheck) bad(at, why string) error {
	return fmt.Errorf("platform: %s %w: %s: %s", c.file, ErrMalformed, at, why)
}

func (c emuCheck) ref(at, why string) error {
	return fmt.Errorf("platform: %s %w: %s: %s", c.file, ErrReference, at, why)
}

// checkEmulation holds a controller's emulation file to its rules.
func checkEmulation(file, controller string, e *Emulation, t *Topology, h *Hardware) error {
	c := emuCheck{file: file, controller: controller, controllers: t.Controllers, levels: t.Controllers[controller].Levels, hw: h}
	if len(e.Recipes) == 0 {
		return c.bad("/recipes", "no recipe")
	}
	held := map[string]bool{}
	for i := range e.Recipes {
		r, at := &e.Recipes[i], "/recipes/"+strconv.Itoa(i)
		if err := c.holds(at, r, len(e.Recipes) == 1, held); err != nil {
			return err
		}
		for _, check := range []func(string, *Recipe) error{c.images, c.machine, c.wiring, c.storage, c.network, c.environment,
			c.links, c.hostSide, c.lines, c.usb, c.scalars, c.clock} {
			if err := check(at, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// holds checks the levels a recipe holds for against the controller's and against those of the recipes before it.
func (c emuCheck) holds(at string, r *Recipe, only bool, held map[string]bool) error {
	if len(r.Levels) == 0 && !only {
		return c.bad(at, "a recipe for every level beside others")
	}
	for j, l := range r.Levels {
		lat := fmt.Sprintf("%s/levels/%d", at, j)
		switch {
		case !slices.Contains(c.levels, l):
			return c.ref(lat, "a level the controller does not list")
		case held[l]:
			return c.bad(lat, "a level held by another recipe")
		}
		held[l] = true
	}
	return nil
}

func (c emuCheck) images(at string, r *Recipe) error {
	seen := map[string]bool{}
	for j, im := range r.Images {
		iat := fmt.Sprintf("%s/images/%d/sha256", at, j)
		switch {
		case !imageDigest.MatchString(im.SHA256):
			return c.bad(iat, "an image digest that is not 64 lowercase hexadecimal characters")
		case seen[im.SHA256]:
			return c.bad(iat, "an image digest twice")
		}
		seen[im.SHA256] = true
	}
	return nil
}

// options holds the pass-through options and globals at at: names, values and what they may open.
func (c emuCheck) options(at string, m map[string]Value, globals bool) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		switch {
		case !passName.MatchString(k) || globals && !strings.Contains(k, "."):
			return c.bad(at, "a name outside the allowed form")
		case opensHost(k, false):
			return c.bad(at, whyOpens)
		case !passValue.MatchString(string(m[k])):
			return c.bad(at, whyOpens)
		}
	}
	return nil
}

func (c emuCheck) driver(at, d string) error {
	switch {
	case !passName.MatchString(d):
		return c.bad(at, "a driver name outside the allowed form")
	case opensHost(d, true):
		return c.bad(at, whyOpens)
	}
	return nil
}

func (c emuCheck) bus(at, b string) error {
	if !passName.MatchString(b) {
		return c.bad(at, "a bus name outside the allowed form")
	}
	return nil
}

func (c emuCheck) machine(at string, r *Recipe) error {
	m := r.Machine
	switch {
	case !passName.MatchString(m.Type):
		return c.bad(at+"/machine/type", "a machine type outside the allowed form")
	case m.Memory != 0 && (m.Memory < 0 || m.Memory%(1<<20) != 0 || m.Memory > maxMemory):
		return c.bad(at+"/machine/memory", "a memory that is no whole number of MiB within the bound")
	}
	if err := c.options(at+"/machine/options", m.Options, false); err != nil {
		return err
	}
	return c.options(at+"/globals", r.Globals, true)
}

// wiring checks the devices and the i2c reads, which share the addresses of the buses. A part behind a multiplexer shares
// them with the others of its channel and with what is on the bus itself, which is on the wire whichever channel is selected;
// the multiplexer's own address is the bus's and every channel's.
func (c emuCheck) wiring(at string, r *Recipe) error {
	type slot struct {
		bus          string
		mux, channel int
		addr         int
	}
	taken := map[slot]bool{}
	// muxes and behind are the addresses of each bus that a multiplexer has, and a part on a channel of one.
	muxes, behind := map[slot]bool{}, map[slot]bool{}
	for _, x := range r.I2C {
		if x.Mux != nil {
			muxes[slot{bus: x.Bus, addr: x.Mux.Address}] = true
			behind[slot{bus: x.Bus, addr: x.Address}] = true
			if x.Kind == PartCPLDConfig {
				behind[slot{bus: x.Bus, addr: x.Address + 3}] = true
			}
		}
	}
	// written is the addresses that a firmware device writes to, which no part of its bus can be at.
	written := map[slot]bool{}
	address := func(at string, s slot, optional bool) error {
		switch {
		case s.addr == 0 && optional:
			return nil
		case s.addr < 0x08 || s.addr > 0x77:
			return c.bad(at, "an address outside 0x08 to 0x77")
		case taken[s] || muxes[slot{bus: s.bus, addr: s.addr}] || s.mux == 0 && behind[s] ||
			written[slot{bus: s.bus, addr: s.addr}]:
			return c.bad(at, "an address of its bus in use")
		}
		taken[s] = true
		return nil
	}
	for j, d := range r.Devices {
		dat := fmt.Sprintf("%s/devices/%d", at, j)
		if err := cmp.Or(c.driver(dat+"/driver", d.Driver), c.bus(dat+"/bus", d.Bus),
			address(dat+"/address", slot{bus: d.Bus, addr: d.Address}, true),
			c.options(dat+"/options", d.Options, false)); err != nil {
			return err
		}
	}
	configured := map[string]bool{}
	for j, x := range r.I2C {
		xat := fmt.Sprintf("%s/i2c/%d", at, j)
		if err := c.bus(xat+"/bus", x.Bus); err != nil {
			return err
		}
		s := slot{bus: x.Bus, addr: x.Address}
		if m := x.Mux; m != nil {
			switch {
			case m.Address < 0x70 || m.Address > 0x77:
				return c.bad(xat+"/mux/address", "a multiplexer's address outside 0x70 to 0x77")
			case m.Channel == nil || *m.Channel < 0 || *m.Channel > 7:
				return c.bad(xat+"/mux/channel", "a channel outside 0 to 7")
			}
			s.mux, s.channel = m.Address, *m.Channel
		}
		if err := cmp.Or(address(xat+"/address", s, false), c.part(xat, x)); err != nil {
			return err
		}
		switch x.Kind {
		case PartPLDM:
			to := slot{bus: x.Bus, addr: x.Controller}
			if x.Controller < 0x08 || x.Controller > 0x77 || taken[to] || muxes[to] || behind[to] {
				return c.bad(xat+"/controller", "an address outside 0x08 to 0x77, or that of a part of the bus")
			}
			written[to] = true
		case PartCPLDConfig:
			s.addr += 3
			if err := address(xat+"/address", s, false); err != nil {
				return err
			}
			if configured[x.Of] {
				return c.bad(xat+"/of", "a part with a configuration port already")
			}
			configured[x.Of] = true
		}
	}
	for j, x := range r.I2C {
		if x.Kind == PartCPLD && x.Of != "" && !configured[x.Of] {
			return c.ref(fmt.Sprintf("%s/i2c/%d/of", at, j), "a part with no configuration port in the recipe")
		}
	}
	if r.SSIF != nil {
		bus, addr := r.SSIF.Bus, r.SSIF.Address
		if err := cmp.Or(c.bus(at+"/ssif/bus", bus), address(at+"/ssif/address", slot{bus: bus, addr: addr}, false)); err != nil {
			return err
		}
	}
	return nil
}

// eepromSizes are the sizes of the 24C parts that take one address of their bus.
var eepromSizes = []Size{128, 256, 4 << 10, 8 << 10, 16 << 10, 32 << 10, 64 << 10}

// pmbusChips are the power parts that tyto plays, and whether each takes the board's shunt, which scales what it reads.
var pmbusChips = map[string]struct{ shunt bool }{"mp5990": {}, "xdp710": {}, "ltc4287": {shunt: true}}

// pmbusReadings are the signals each of those parts reads.
var pmbusReadings = []string{"vin", "vout", "iout", "pin", "temp"}

const maxShunt = 10000 // micro-ohms

// cpldChips are the parts whose configuration port tyto plays.
var cpldChips = []string{"lcmxo2-4000hc", "lcmxo3lf-4300c"}

// clockChips are the register maps of a clock chip that tyto plays.
var clockChips = []string{"nct3018y"}

// part checks a part of an i2c entry: its kind and the keys that kind takes, and no other.
func (c emuCheck) part(at string, x RecipeI2C) error {
	has := map[string]bool{"signal": x.Signal != "", "size": x.Size != 0, "fru": x.FRU != nil, "registers": len(x.Registers) > 0,
		"chip": x.Chip != "", "of": x.Of != "", "signals": x.Signals != nil, "shunt": x.Shunt != 0,
		"controller": x.Controller != 0, "firmware": x.Firmware != "", "iana": x.IANA != 0, "uuid": x.UUID != "",
		"component": x.Component != 0}
	takes := map[string][]string{PartSensor: {"signal"}, PartEEPROM: {"size", "fru"}, PartCPLD: {"registers"},
		PartClock: {"chip"}, PartPMBus: {"chip", "of", "signals"},
		PartPLDM: {"controller", "of", "firmware", "iana", "uuid", "component"}, PartCPLDConfig: {"chip", "of", "firmware"},
	}[x.Kind]
	if x.Kind == PartPMBus && pmbusChips[x.Chip].shunt {
		takes = append(takes, "shunt")
	}
	switch {
	case x.Kind == "":
		return c.bad(at+"/kind", "a part without its kind, which every part of i2c has: "+
			"sensor, eeprom, cpld, cpld-config, clock, pmbus or pldm")
	case takes == nil:
		return c.bad(at+"/kind", "a part that is none of sensor, eeprom, cpld, cpld-config, clock, pmbus and pldm")
	}
	for _, key := range []string{"signal", "size", "fru", "registers", "chip", "of", "signals", "shunt", "controller", "firmware",
		"iana", "uuid", "component"} {
		switch {
		case slices.Contains(takes, key) && !has[key]:
			return c.bad(at+"/"+key, "a "+x.Kind+" without it")
		case !slices.Contains(takes, key) && has[key] && (key != "of" || x.Kind != PartCPLD):
			return c.bad(at+"/"+key, "a key that a "+x.Kind+" has not")
		}
	}
	switch x.Kind {
	case PartSensor:
		if _, ok := c.hw.Signals[x.Signal]; !ok {
			return c.ref(at+"/signal", "a signal the hardware does not have")
		}
	case PartEEPROM:
		if !slices.Contains(eepromSizes, x.Size) {
			return c.bad(at+"/size", "a size that no 24C part of one address has")
		}
	case PartClock:
		if !slices.Contains(clockChips, x.Chip) {
			return c.bad(at+"/chip", "a clock chip that is none tyto knows")
		}
	case PartCPLDConfig:
		part, ok := c.hw.Components[x.Of]
		switch {
		case !slices.Contains(cpldChips, x.Chip):
			return c.bad(at+"/chip", "a CPLD that is none tyto knows")
		case !ok:
			return c.ref(at+"/of", "a part the hardware does not have")
		case !slices.Contains(part.Firmware, x.Firmware):
			return c.ref(at+"/firmware", "firmware the part does not have")
		}
	case PartCPLD:
		return c.registers(at+"/registers", x.Registers)
	case PartPMBus:
		return c.power(at, x)
	case PartPLDM:
		return c.firmwareDevice(at, x)
	}
	return nil
}

// power checks a PMBus part: its chip, the component it is, which has power of its own, its signals and its shunt.
func (c emuCheck) power(at string, x RecipeI2C) error {
	if _, ok := pmbusChips[x.Chip]; !ok {
		return c.bad(at+"/chip", "a power part that is none tyto knows")
	}
	if _, ok := c.hw.Components[x.Of]; !ok || !slices.Contains(c.hw.Statechart[x.Of].Regions, "power") {
		return c.ref(at+"/of", "a part the hardware does not have, or one with no power")
	}
	if pmbusChips[x.Chip].shunt && (x.Shunt < 1 || x.Shunt > maxShunt) {
		return c.bad(at+"/shunt", "a shunt outside 1 to 10000 micro-ohms")
	}
	for _, r := range pmbusReadings {
		signal, ok := x.Signals[r]
		if !ok {
			return c.bad(at+"/signals/"+r, "a reading without its signal")
		}
		if _, known := c.hw.Signals[signal]; !known {
			return c.ref(at+"/signals/"+r, "a signal the hardware does not have")
		}
	}
	if len(x.Signals) != len(pmbusReadings) {
		return c.bad(at+"/signals", "a reading the part has not")
	}
	return nil
}

// firmwareDevice checks the part that a PLDM firmware device updates: it has that firmware, and the controller, which hands
// the images on, flashes it.
func (c emuCheck) firmwareDevice(at string, x RecipeI2C) error {
	part, ok := c.hw.Components[x.Of]
	switch {
	case !ok:
		return c.ref(at+"/of", "a part the hardware does not have")
	case !slices.Contains(part.Firmware, x.Firmware):
		return c.ref(at+"/firmware", "firmware the part does not have")
	case !slices.ContainsFunc(c.hw.Wiring[c.controller].Flash, func(p string) bool { ok, _ := path.Match(p, x.Of); return ok }):
		return c.ref(at+"/of", "a part the controller does not flash")
	case !uuid.MatchString(x.UUID):
		return c.bad(at+"/uuid", "a UUID that is not 36 characters of lowercase hexadecimal in groups")
	}
	return nil
}

// registers checks the registers of a CPLD: their places, what each reads, and the part it reads of.
func (c emuCheck) registers(at string, regs []RecipeRegister) error {
	seen := map[int]bool{}
	for j, g := range regs {
		gat := fmt.Sprintf("%s/%d", at, j)
		if g.At < 0 || g.At > 255 || seen[g.At] {
			return c.bad(gat+"/at", "a place outside 0 to 255 or in use")
		}
		seen[g.At] = true
		_, part := c.hw.Components[g.Of]
		_, computer := c.hw.Computers[g.Of]
		switch g.Reads {
		case ReadsPresence, ReadsVersion:
			if !part {
				return c.ref(gat+"/of", "a part the hardware does not have")
			}
		case ReadsPower:
			if !slices.Contains(c.hw.Statechart[g.Of].Regions, "power") || !part && !computer {
				return c.ref(gat+"/of", "a part or computer with no power")
			}
		default:
			return c.bad(gat+"/reads", "a read that is none of presence, power and version")
		}
		switch {
		case g.Reads != ReadsVersion && g.Firmware != "":
			return c.bad(gat+"/firmware", "a key that only a version has")
		case g.Reads != ReadsVersion && g.Field != 0:
			return c.bad(gat+"/field", "a key that only a version has")
		case g.Reads != ReadsVersion:
		case g.Firmware == "":
			return c.bad(gat+"/firmware", "a version without the firmware")
		case !slices.Contains(c.hw.Components[g.Of].Firmware, g.Firmware):
			return c.ref(gat+"/firmware", "firmware the part does not have")
		case g.Field < 0 || g.Field > 3:
			return c.bad(gat+"/field", "a number outside 0 to 3")
		}
	}
	return nil
}

func (c emuCheck) storage(at string, r *Recipe) error {
	if len(r.Storage) == 0 || r.Storage[0].As != StorageFlash {
		return c.bad(at+"/storage", "no boot flash first")
	}
	type drive struct {
		as string
		n  int
	}
	var flashes Size
	// An eMMC is the third card of the board's SD controllers, as the emulator numbers them.
	taken, next := map[drive]bool{}, map[string]int{StorageEMMC: 2}
	held := map[RecipeHolds]bool{}
	for j, s := range r.Storage {
		sat := fmt.Sprintf("%s/storage/%d", at, j)
		if s.As != StorageFlash && s.As != StorageEMMC {
			return c.bad(sat+"/as", "a storage that is neither flash nor emmc")
		}
		largest := Size(maxFlash)
		if s.As == StorageEMMC {
			largest = maxEMMC
		}
		if s.Size <= 0 || s.Size > largest {
			return c.bad(sat+"/size", "a size that is not above 0 and within the bound")
		}
		if s.As == StorageFlash {
			flashes += s.Size
		}
		n, where := next[s.As], sat
		if s.Index != nil {
			n, where = *s.Index, sat+"/index"
		}
		if n < 0 || n > maxIndex || taken[drive{s.As, n}] {
			return c.bad(where, "an index past the interface's or in use")
		}
		taken[drive{s.As, n}], next[s.As] = true, n+1
		r.Storage[j].Index = &n
		if err := c.pieces(sat, s); err != nil {
			return err
		}
		if s.Holds != nil {
			if err := c.heldFlash(sat, j, s, held); err != nil {
				return err
			}
		}
	}
	// What the pieces of an eMMC write is only known from the image, so the build counts that.
	if flashes > MaxWritten {
		return c.bad(at+"/storage", "flashes beyond the bound in all")
	}
	return nil
}

// heldFlash checks a flash that is a part's own: which drive may be one, and the part's firmware it holds, which no two
// drives hold.
func (c emuCheck) heldFlash(at string, j int, s RecipeStorage, held map[RecipeHolds]bool) error {
	h := *s.Holds
	part, known := c.hw.Components[h.Component]
	switch {
	case s.As != StorageFlash:
		return c.bad(at+"/holds", "a part's image on a storage that is no flash")
	case j == 0:
		return c.bad(at+"/holds", "a part's image on the boot flash, which is the controller's")
	case s.Index == nil:
		return c.bad(at+"/index", "a part's flash without the index of the board's drive it is")
	case len(s.Pieces) > 0:
		return c.bad(at+"/pieces", "pieces of the image in a part's flash")
	case !known:
		return c.ref(at+"/holds/component", "a part the hardware does not have")
	case !slices.ContainsFunc(c.hw.Wiring[c.controller].Flash, func(p string) bool {
		ok, _ := path.Match(p, h.Component)
		return ok
	}):
		return c.ref(at+"/holds/component", "a part the controller does not flash")
	case !slices.Contains(part.Firmware, h.Firmware):
		return c.ref(at+"/holds/firmware", "firmware the part does not have")
	case h.Format != FormatFFS:
		return c.bad(at+"/holds/format", "a format that is none tyto writes")
	case held[h]:
		return c.bad(at+"/holds", "a firmware of a part that another flash holds")
	case s.Size < 3*ffsBlock || s.Size%ffsBlock != 0:
		return c.bad(at+"/size", "a size that no image of the format fits")
	}
	held[h] = true
	return nil
}

// pieces checks that each piece lies within its storage and that no two overlap. A piece of no length is judged by its
// start alone, as one byte.
func (c emuCheck) pieces(at string, s RecipeStorage) error {
	type span struct {
		from, to Size
		j        int
	}
	spans := make([]span, 0, len(s.Pieces))
	for j, p := range s.Pieces {
		pat := fmt.Sprintf("%s/pieces/%d", at, j)
		switch {
		case p.At < 0 || p.At >= s.Size:
			return c.bad(pat, "a piece that starts outside its storage")
		case p.Length < 0 || p.Length > s.Size-p.At:
			return c.bad(pat, "a piece that ends outside its storage")
		case p.From < 0 || p.From > maxEMMC-max(p.Length, 1):
			return c.bad(pat+"/from", "an offset outside any image the storage could take")
		}
		spans = append(spans, span{p.At, p.At + max(p.Length, 1), j})
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	var reach span
	for k, sp := range spans {
		if k > 0 && sp.from < reach.to {
			return c.bad(fmt.Sprintf("%s/pieces/%d", at, max(sp.j, reach.j)), "pieces that overlap")
		}
		if k == 0 || sp.to > reach.to {
			reach = sp
		}
	}
	return nil
}

func (c emuCheck) network(at string, r *Recipe) error {
	serving := 0
	seen := map[string]bool{}
	for j, p := range r.Network {
		pat := fmt.Sprintf("%s/network/%d/port", at, j)
		switch {
		case !id.MatchString(p.Port):
			return c.bad(pat, "a port name outside the allowed form")
		case seen[p.Port]:
			return c.bad(pat, "a port twice")
		}
		seen[p.Port] = true
		if p.Serves {
			serving++
		}
	}
	if serving != 1 {
		return c.bad(at+"/network", "not exactly one serving port")
	}
	return nil
}

func (c emuCheck) environment(at string, r *Recipe) error {
	e := r.Environment
	if e == nil {
		return nil
	}
	eat := at + "/environment"
	switch {
	case e.Size < 8 || e.Size > maxEnvironment:
		return c.bad(eat+"/size", "a size outside 8 bytes to 1 MiB")
	case e.At < 0 || e.At > r.Storage[0].Size-e.Size:
		return c.bad(eat, "an environment outside the boot flash")
	case len(e.Set) == 0:
		return c.bad(eat+"/set", "no variable")
	}
	if d := e.Defaults; d != nil {
		switch {
		case d.Size < 1 || d.Size > maxEnvironment:
			return c.bad(eat+"/defaults/size", "a size outside 1 byte to 1 MiB")
		case d.At < 0 || d.At > maxEMMC-d.Size:
			return c.bad(eat+"/defaults/at", "an offset outside any image")
		}
	}
	ports := map[string]bool{}
	for _, p := range r.Network {
		ports[p.Port] = true
	}
	used := Size(1)
	for _, v := range e.Set {
		vat, text := eat+"/set", v.Value.Text
		if n := len(v.Name); n < 1 || n > 64 || !printable(v.Name) || strings.ContainsAny(v.Name, "= ") {
			return c.bad(vat, "a variable name that is not 1 to 64 printable characters without = or space")
		}
		vat += "/" + pointer.Replace(v.Name)
		switch {
		case v.Value.MAC != "" && !ports[v.Value.MAC]:
			return c.ref(vat, "the address of a port the network does not list")
		case v.Value.MAC != "":
			text = macText
		case !printable(text):
			return c.bad(vat, "a value that is not printable ASCII")
		}
		used += Size(len(v.Name) + len(text) + 2)
	}
	if used > e.Size-4 {
		return c.bad(eat+"/set", "variables that do not fit the environment")
	}
	return nil
}

func (c emuCheck) links(at string, r *Recipe) error {
	for j, l := range r.Links {
		lat := fmt.Sprintf("%s/links/%d", at, j)
		if _, ok := c.controllers[l.To]; !ok {
			return c.ref(lat+"/to", "a controller the topology does not list")
		}
		net, err := netip.ParsePrefix(l.Net)
		peer, perr := netip.ParseAddr(l.Peer)
		if err := cmp.Or(c.driver(lat+"/as", l.As), c.bus(lat+"/bus", l.Bus),
			c.options(lat+"/options", l.Options, false)); err != nil {
			return err
		}
		switch {
		case err != nil || !net.Addr().Is4() || net.Bits() < 8 || net.Bits() > 30:
			return c.bad(lat+"/net", "a network that is no IPv4 prefix of 8 to 30 bits")
		case perr != nil || !net.Contains(peer):
			return c.bad(lat+"/peer", "a peer outside the network")
		case l.Port < 1 || l.Port > 65535:
			return c.bad(lat+"/port", "a port outside 1 to 65535")
		}
	}
	return nil
}

// hostSide refuses, for a controller other than the BMC, what only the BMC has toward the host.
func (c emuCheck) hostSide(at string, r *Recipe) error {
	if c.controller == bmcController {
		return nil
	}
	for _, k := range []struct {
		name string
		has  bool
	}{{"lines", len(r.Lines) > 0}, {"kcs", r.KCS != 0}, {"console", r.Console != ""}, {"i2c", len(r.I2C) > 0},
		{"ssif", r.SSIF != nil}, {"usb", r.USB != nil}} {
		if k.has {
			return c.bad(at+"/"+k.name, "a key that only the BMC's file has: it alone is wired to the host")
		}
	}
	return nil
}

func (c emuCheck) lines(at string, r *Recipe) error {
	pins := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(r.Lines)) {
		l, lat := r.Lines[k], at+"/lines/"+k
		switch {
		case !slices.Contains(lineKeys, k):
			return c.bad(at+"/lines", "a line outside the closed list")
		case !pin.MatchString(l.Pin):
			return c.bad(lat+"/pin", "a pin the machine has not")
		case l.Active != "low" && l.Active != "high":
			return c.bad(lat+"/active", "an active level that is neither low nor high")
		case len(l.Name) > 64 || !printable(l.Name):
			return c.bad(lat+"/name", "a note that is not up to 64 printable characters")
		case pins[l.Pin]:
			return c.bad(lat+"/pin", "a pin of another line")
		case l.Mode != "" && (k != "power-out" || l.Mode != LineLevel):
			return c.bad(lat+"/mode", "a mode that is not level on the power line")
		case (l.Delay != LineDelay{}) && undelayed[k]:
			return c.bad(lat+"/delay", "a delay on an output or a button")
		case l.Delay.Assert < 0 || l.Delay.Assert > maxLineDelay || l.Delay.Deassert < 0 || l.Delay.Deassert > maxLineDelay:
			return c.bad(lat+"/delay", "a delay that is not from 0 to 1 second")
		}
		pins[l.Pin] = true
	}
	return nil
}

func (c emuCheck) usb(at string, r *Recipe) error {
	switch u := r.USB; {
	case u == nil:
		return nil
	case len(u.Hub) > maxHub || !hubPath.MatchString(u.Hub):
		return c.bad(at+"/usb/hub", "a hub that is no path below /machine of up to 128 bytes")
	case u.Ports < 1 || u.Ports > maxUSBPorts:
		return c.bad(at+"/usb/ports", "a number of ports outside 1 to 7")
	}
	return c.driver(at+"/usb/driver", r.USB.Driver)
}

// clockLayouts are the register layouts of a real-time clock that tyto writes, and clockSpan what one takes from its address.
var clockLayouts = []string{"two-counter"}

const clockSpan = 20

func (c emuCheck) clock(at string, r *Recipe) error {
	k := r.Clock
	switch {
	case k == nil:
		return nil
	case slices.ContainsFunc(r.I2C, func(x RecipeI2C) bool { return x.Kind == PartClock }):
		return c.bad(at+"/clock", "a clock of the registers beside a clock chip, which would give the firmware two")
	case !slices.Contains(clockLayouts, k.RTC):
		return c.bad(at+"/clock/rtc", "a layout of registers that is none tyto knows")
	case k.At == 0 || k.At%4 != 0 || k.At > math.MaxUint32-clockSpan+1:
		return c.bad(at+"/clock/at", "an address that is no whole word with the registers after it")
	}
	return nil
}

func (c emuCheck) scalars(at string, r *Recipe) error {
	switch {
	case r.KCS != 0 && (r.KCS < 1 || r.KCS > 4):
		return c.bad(at+"/kcs", "a channel outside 1 to 4")
	case r.KCS != 0 && r.SSIF != nil:
		return c.bad(at+"/ssif", "an interface beside the KCS channel, which the host has one of")
	case r.Console != "" && !console.MatchString(r.Console):
		return c.bad(at+"/console", "a console that is no serial port of ttyS0 to ttyS15")
	case r.Ready.Within <= 0 || r.Ready.Within > maxReady:
		return c.bad(at+"/ready/within", "a bound that is not above 0 and within 30 minutes")
	}
	return nil
}
