// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/yamlread"
)

// OEMCommand is a row of the OEM and group-extension commands: the requests it takes, and what it answers and does.
type OEMCommand struct {
	NetFn *uint8 `yaml:"netFn"`
	// Group is whose the command is, where the network function is of many: a defining body's code or a manufacturer's number.
	Group   *uint32 `yaml:"group,omitempty"`
	Command *uint8  `yaml:"command"`
	Level   Level   `yaml:"level"`
	// Length is how many bytes a request has after its group, any where it is left out. A Write has that of StartsWith and its
	// value.
	Length *int `yaml:"length,omitempty"`
	// StartsWith is what those bytes begin with, in hexadecimal.
	StartsWith string     `yaml:"startsWith,omitempty"`
	Code       uint8      `yaml:"code,omitempty"`
	Answer     []OEMField `yaml:"answer,omitempty"`
	// Act is what the system's computer is to do, in the words that a set maps its resets to.
	Act   string    `yaml:"act,omitempty"`
	Guard *OEMGuard `yaml:"guard,omitempty"`
	Write *OEMWrite `yaml:"write,omitempty"`
}

// OEMField is a part of an answer: bytes in hexadecimal, or what a source has, which is a key of the machine, a part's presence
// or a place, `<path>#<pointer>`, in the controller's tree.
type OEMField struct {
	Value   string `yaml:"value,omitempty"`
	Source  string `yaml:"source,omitempty"`
	OEMForm `yaml:",inline"`
}

// OEMWrite is a setting at a place, which the bytes of a request after its StartsWith give the value of.
type OEMWrite struct {
	At      string `yaml:"at"`
	OEMForm `yaml:",inline"`
}

// OEMGuard is the state that the host must be in for an act, HostOn or HostOff, and the code that refuses it in the other.
type OEMGuard struct {
	Host string `yaml:"host"`
	Code uint8  `yaml:"code"`
}

// The states of OEMGuard.
const (
	HostOn  = "on"
	HostOff = "off"
)

// OEMForm is how bytes say a value: one of its fields but for BigEndian, which is of an Integer.
type OEMForm struct {
	Text      *int             `yaml:"text,omitempty"`    // how many bytes, filled with zeros
	Integer   *int             `yaml:"integer,omitempty"` // how many bytes: 1, 2 or 4
	BigEndian bool             `yaml:"bigEndian,omitempty"`
	Version   *string          `yaml:"version,omitempty"` // the pattern that finds its two bytes: DeviceVersion
	Words     map[string]uint8 `yaml:"words,omitempty"`
}

// DeviceVersion is the pattern of OEMForm.Version that the version of the family is, by which Get Device ID has a revision.
const DeviceVersion = "device"

const (
	// maxOEMRows is under the 256 up to which ipmi.OEMMatch.Covers tells every row that no request gets to.
	maxOEMRows = 128
	// maxOEMData is the most bytes of a request that a row may tell of.
	maxOEMData = 255
	// maxOEMAnswer is the most bytes of an answer that fits every framing.
	maxOEMAnswer = 247
)

// Size is how many bytes a value has.
func (f OEMForm) Size() int {
	switch {
	case f.Text != nil:
		return *f.Text
	case f.Integer != nil:
		return *f.Integer
	case f.Version != nil:
		return 2
	}
	return 1
}

// Bytes say a value, if the form can: a text is cut to its field after a whole character and has no zero in it, which would
// end it, a number is rounded, and revision reads a version.
func (f OEMForm) Bytes(value string, revision Revision) ([]byte, bool) {
	switch {
	case f.Text != nil:
		n := min(*f.Text, len(value))
		for n > 0 && n < len(value) && !utf8.RuneStart(value[n]) {
			n--
		}
		return append([]byte(value[:n]), make([]byte, *f.Text-n)...), !strings.Contains(value, "\x00")
	case f.Version != nil:
		r, ok := revision(value)
		return []byte{r.Major, r.Minor}, ok
	case f.Integer == nil:
		if b, ok := f.Words[value]; ok {
			return []byte{b}, true
		}
		return nil, false
	}
	n, err := strconv.ParseFloat(value, 64)
	if n = math.Round(n); err != nil || !(n >= 0 && n < math.Exp2(float64(8**f.Integer))) {
		return nil, false
	}
	out := binary.LittleEndian.AppendUint32(nil, uint32(n))[:*f.Integer]
	if f.BigEndian {
		slices.Reverse(out)
	}
	return out, true
}

// Value is what bytes of the form's size say, if it is anything. A Version's say nothing.
func (f OEMForm) Value(b []byte) (string, bool) {
	switch {
	case f.Text != nil:
		text := strings.TrimRight(string(b), "\x00")
		return text, utf8.ValidString(text) && !strings.Contains(text, "\x00")
	case f.Integer != nil:
		var n uint32
		for i := range b {
			at := i
			if !f.BigEndian {
				at = len(b) - 1 - i
			}
			n = n<<8 | uint32(b[at])
		}
		return strconv.FormatUint(uint64(n), 10), true
	}
	for word, byWord := range f.Words {
		if byWord == b[0] {
			return word, true
		}
	}
	return "", false
}

// Match is the requests that the row, which loaded, takes.
func (c OEMCommand) Match() ipmi.OEMMatch {
	m := ipmi.OEMMatch{NetFn: *c.NetFn, Command: *c.Command, Length: -1}
	m.Data, _ = hex.DecodeString(c.StartsWith)
	if g := c.Group; g != nil {
		m.Group = binary.LittleEndian.AppendUint32(nil, *g)[:ipmi.GroupSize(*c.NetFn)]
	}
	if c.Length != nil {
		m.Length = *c.Length
	}
	if c.Write != nil {
		m.Length = len(m.Data) + c.Write.Size()
	}
	return m
}

// misreadOEM refuses a number of the OEM commands n at at that is not written as yamlread.Whole has it, by its place but for a
// key of words, which is the file's own.
func misreadOEM(n *yaml.Node, at string) error {
	if n.Kind == yaml.ScalarNode {
		if _, ok := yamlread.Whole(n); !ok && (n.ShortTag() == "!!int" || n.ShortTag() == "!!float") {
			return invalid(at + ": a number that is neither decimal digits nor 0x and hexadecimal digits")
		}
		return nil
	}
	for i, c := range n.Content {
		place := fmt.Sprintf("%s/%d", at, i)
		if n.Kind == yaml.MappingNode {
			if i%2 == 0 {
				continue
			}
			key := n.Content[i-1].Value
			place = at + "/" + key
			switch {
			case strings.HasSuffix(at, "/words"):
				place = at
			case key == "startsWith", key == "value" && c.Kind == yaml.ScalarNode:
				continue // bytes in hexadecimal, which need no quotes
			}
		}
		if err := misreadOEM(c, place); err != nil {
			return err
		}
	}
	return nil
}

// checkOEM refuses rows of commands that tyto serves or never would, that say nothing to a request or answer, or that none
// gets to. What a row names of the machine and the tree is judged beside them.
func (i IPMI) checkOEM(bad func(place, says string) error) error {
	rows := i.OEM.V
	switch {
	case i.OEM.From != "" && len(rows) == 0:
		return bad("/oem/value", "an empty list")
	case len(rows) > maxOEMRows:
		return bad("/oem/value", fmt.Sprintf("over %d rows", maxOEMRows))
	}
	matches := make([]ipmi.OEMMatch, len(rows))
	for n, c := range rows {
		at := fmt.Sprintf("/oem/value/%d", n)
		if key, err := c.check(); err != nil {
			return bad(at+key, err.Error())
		}
		matches[n] = c.Match()
		if slices.ContainsFunc(matches[:n], func(m ipmi.OEMMatch) bool { return m.Covers(matches[n]) }) {
			return bad(at, "a row that no request gets to, as one before it takes them all")
		}
	}
	for n, l := range i.CommandLevels.V {
		if slices.ContainsFunc(matches, func(m ipmi.OEMMatch) bool { return m.NetFn == *l.NetFn && m.Command == *l.Command }) {
			return bad(fmt.Sprintf("/commandLevels/value/%d", n), "a level for a command of oem, whose rows have their own")
		}
	}
	return nil
}

var (
	errNoHex     = errors.New("no bytes in hexadecimal")
	errForm      = errors.New("not one form of text, integer, version and words")
	errEither    = errors.New("not one of a value and a source")
	errPlace     = errors.New("no place, which is a path and the pointer of a member")
	errBoot      = errors.New("a place of the boot settings, which are no command's")
	errLongOEM   = fmt.Errorf("an answer of over %d bytes", maxOEMAnswer)
	errLongMatch = fmt.Errorf("over %d bytes", maxOEMData)
)

// check is why no controller could serve the row, with the key at fault.
func (c OEMCommand) check() (key string, err error) {
	if c.NetFn == nil || c.Command == nil || c.Level == 0 {
		return "", errors.New("a command without its netFn, its command or its level")
	}
	if c.Level == NoAccess {
		return "/level", errors.New(noLevel)
	}
	if key, err = c.checkGroup(); err != nil {
		return key, err
	}
	start, err := hex.DecodeString(c.StartsWith)
	switch {
	case err != nil:
		return "/startsWith", errNoHex
	case len(start) > maxOEMData:
		return "/startsWith", errLongMatch
	case c.Length == nil:
	case *c.Length > maxOEMData:
		return "/length", errLongMatch
	case *c.Length < len(start):
		return "/length", errors.New("a length under that of the row's startsWith")
	case c.Write != nil:
		return "/length", errors.New("a length beside a write, which has that of the row's startsWith and the value")
	}
	if key, err = c.checkAnswer(); err != nil {
		return key, err
	}
	return c.checkDoing(len(start))
}

func (c OEMCommand) checkGroup() (key string, err error) {
	switch fn, g := *c.NetFn, c.Group; {
	case !ipmi.IsRequest(fn) || fn < ipmi.NetFnGroup:
		return "/netFn", errors.New("a network function that is neither a vendor's nor of a group")
	case fn == ipmi.NetFnGroup && (g == nil || *g > math.MaxUint8):
		return "/group", errors.New("no code of a defining body, which is one byte")
	case fn == ipmi.NetFnGroup && *g == ipmi.BodyRedfish:
		return "/group", errors.New(
			"the body of the commands that give credentials for Redfish, which are never served over LAN")
	case fn == ipmi.NetFnOEMGroup && (g == nil || *g >= 1<<24):
		return "/group", errors.New("no manufacturer number, which is three bytes")
	case ipmi.GroupSize(fn) == 0 && g != nil:
		return "/group", errors.New("a group that the network function has no place for")
	}
	return "", nil
}

func (c OEMCommand) checkAnswer() (key string, err error) {
	size := ipmi.GroupSize(*c.NetFn)
	for n, f := range c.Answer {
		at := fmt.Sprintf("/answer/%d", n)
		if (f.Value == "") == (f.Source == "") {
			return at, errEither
		}
		if f.Source != "" {
			if c.Act != "" || c.Write != nil {
				return at + "/source", errors.New("a source in the answer to an act or a write")
			}
			if strings.HasPrefix(f.Source, "/") {
				if err := checkPlace(f.Source); err != nil {
					return at + "/source", err
				}
			}
			if key, err := f.check(); err != nil {
				return at + key, err
			}
			size += f.Size()
			continue
		}
		b, err := hex.DecodeString(f.Value)
		switch {
		case err != nil:
			return at + "/value", errNoHex
		case f.forms() > 0 || f.BigEndian:
			return at, errors.New("a form for a value, which is bytes already")
		}
		size += len(b)
	}
	if size > maxOEMAnswer {
		return "/answer", errLongOEM
	}
	return "", nil
}

// checkPlace refuses what is no place, and one of the boot override or the boot order, whose values are judged together.
func checkPlace(at string) error {
	_, pointer, _ := strings.Cut(at, "#")
	switch {
	case !IsPlace(at):
		return errPlace
	case strings.HasPrefix(pointer, "/Boot/"):
		return errBoot
	}
	return nil
}

// checkDoing is check for the act or the write of a row whose startsWith has so many bytes.
func (c OEMCommand) checkDoing(start int) (key string, err error) {
	if g := c.Guard; g != nil {
		switch {
		case c.Act == "":
			return "/guard", errors.New("a guard of no act")
		case g.Host != HostOn && g.Host != HostOff:
			return "/guard/host", errors.New("neither on nor off")
		case g.Code == 0:
			return "/guard/code", errors.New("a refusal of code zero, which says that all is well")
		}
	}
	w := c.Write
	if w == nil {
		return "", nil
	}
	if c.Act != "" {
		return "", errors.New("an act and a write")
	}
	if err := checkPlace(w.At); err != nil {
		return "/write/at", err
	}
	if key, err := w.check(); err != nil {
		return "/write" + key, err
	}
	seen := map[uint8]bool{}
	for _, b := range w.Words {
		seen[b] = true
	}
	switch {
	case w.Version != nil:
		return "/write/version", errors.New("a version, which its two bytes do not give back")
	case len(seen) < len(w.Words):
		return "/write/words", errors.New("two words of one byte, which a write cannot tell apart")
	case start+w.Size() > maxOEMData:
		return "/write", fmt.Errorf("%w with the row's startsWith", errLongMatch)
	}
	return "", nil
}

// forms is how many forms are stated.
func (f OEMForm) forms() (n int) {
	for _, stated := range []bool{f.Text != nil, f.Integer != nil, f.Version != nil, f.Words != nil} {
		if stated {
			n++
		}
	}
	return n
}

func (f OEMForm) check() (key string, err error) {
	switch {
	case f.forms() != 1:
		return "", errForm
	case f.Text != nil && (*f.Text < 1 || *f.Text > maxOEMAnswer):
		return "/text", fmt.Errorf("a text outside 1 to %d bytes", maxOEMAnswer)
	case f.Integer != nil && *f.Integer != 1 && *f.Integer != 2 && *f.Integer != 4:
		return "/integer", errors.New("an integer that is not of 1, 2 or 4 bytes")
	case f.Version != nil && *f.Version != DeviceVersion:
		return "/version", errors.New("a pattern of versions there is not: there is device")
	case f.Words != nil && len(f.Words) == 0:
		return "/words", errors.New("no words")
	case f.BigEndian && (f.Integer == nil || *f.Integer == 1):
		return "/bigEndian", errors.New("an order of bytes for what has none")
	}
	return "", nil
}

// oemText says of each row whose command it is and what it shows or does. The bytes of a constant answer it leaves out.
func oemText(rows []OEMCommand) string {
	out := make([]string, len(rows))
	for i, c := range rows {
		text := fmt.Sprintf("0x%02x/0x%02x", *c.NetFn, *c.Command)
		if c.Group != nil {
			text += fmt.Sprintf(" of 0x%0*x", 2*ipmi.GroupSize(*c.NetFn), *c.Group)
		}
		text += " at " + c.Level.String()
		var sources []string
		for _, f := range c.Answer {
			if f.Source != "" {
				sources = append(sources, f.Source)
			}
		}
		switch {
		case c.Act != "":
			text += " does " + c.Act
		case c.Write != nil:
			text += " sets " + c.Write.At
		case sources != nil:
			text += " shows " + strings.Join(sources, ", ")
		default:
			text += " constant"
		}
		out[i] = text
	}
	return strings.Join(out, "; ")
}
