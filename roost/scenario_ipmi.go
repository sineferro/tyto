// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
)

// MaxIPMIData is the most data bytes that a command of an IPMI step or its answer has. A managed system that tyto serves
// reads a datagram of as many under every cipher suite.
const MaxIPMIData = 512

// The most bytes of a user's name and password over IPMI.
const (
	MaxIPMIUser     = 16
	MaxIPMIPassword = 20
)

// defaultSuite is the id of the cipher suite that a session is opened with where the step names none.
const defaultSuite = 17

// privileges are the privilege levels a session may be at, in the order of their numbers, which start at 1.
var privileges = []string{"callback", "user", "operator", "administrator"}

// IPMI is one command over IPMI over LAN, in a session of Login at Level under the cipher Suite. An Expect that its
// login is refused goes with no command.
type IPMI struct {
	Login   IPMILogin `yaml:"login"`
	Level   string    `yaml:"level"`
	Suite   *Num      `yaml:"suite"`
	NetFn   *Num      `yaml:"netFn"`
	Command *Num      `yaml:"command"`
	Data    Doc       `yaml:"data"`
	Expect  *Expect   `yaml:"expect"`
	Save    []Save    `yaml:"save"`
}

// Num is a whole number from zero up, written in decimal digits with no zero before them, or as 0x and hexadecimal digits. Of
// the other forms that YAML has, some are another number to a reader, as 010 is, so one reads as a Num that the check of the
// scenario refuses by the step.
type Num int

const misread Num = -1

var numForm = regexp.MustCompile(`^(0|[1-9][0-9]*|0x[0-9a-fA-F]+)$`)

// UnmarshalYAML reads a number however YAML writes one.
func (v *Num) UnmarshalYAML(n *yaml.Node) error {
	switch tag := n.ShortTag(); {
	case tag != "!!int" && tag != "!!float":
		return errUnion
	case !numForm.MatchString(n.Value):
		*v = misread
		return nil
	}
	i, err := strconv.ParseInt(n.Value, 0, strconv.IntSize)
	if err != nil {
		i = math.MaxInt
	}
	*v = Num(i)
	return nil
}

// numbers refuses those that are not written as a Num is. One that is not given is nil.
func numbers(list ...*Num) error {
	if slices.ContainsFunc(list, func(v *Num) bool { return v != nil && *v == misread }) {
		return bad("a number that is neither decimal digits nor 0x and hexadecimal digits")
	}
	return nil
}

// IPMILogin is a Login, empty where what was written is none, which the check of the scenario refuses by the step.
type IPMILogin struct{ Login }

// UnmarshalYAML reads what a Login is, and takes what is none.
func (l *IPMILogin) UnmarshalYAML(n *yaml.Node) error {
	_ = l.Login.UnmarshalYAML(n) // which leaves it empty then
	return nil
}

// Privilege is the level of the step's session, an administrator's where it names none.
func (s *IPMI) Privilege() ipmi.Privilege {
	if s.Level == "" {
		return ipmi.PrivilegeAdministrator
	}
	return ipmi.Privilege(slices.Index(privileges, s.Level) + 1) //nolint:gosec // one of four
}

// Cipher is the cipher suite of the step's session, and whether tyto serves it.
func (s *IPMI) Cipher() (ipmi.Suite, bool) {
	id := Num(defaultSuite)
	if s.Suite != nil {
		id = *s.Suite
	}
	if !isByte(id) {
		return ipmi.Suite{}, false
	}
	return ipmi.LookupSuite(uint8(id)) //nolint:gosec // a byte
}

// Refused says whether the step expects that its login is refused.
func (s *IPMI) Refused() bool { return s.Expect != nil && s.Expect.Login != "" }

// Offset is the place in an answer's data that s writes, as decimal does.
func Offset(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 0 && n < MaxIPMIData && strconv.Itoa(n) == s
}

// FillBytes is the bytes that s writes in hexadecimal with each placeholder put the text of its value in. A value is whole
// bytes written so too: a number is none, whose digits would be read as hexadecimal ones.
func FillBytes(s string, lookup func(name string) ([]byte, bool)) ([]byte, bool) {
	text, ok := FillText(s, func(name string) ([]byte, bool) {
		raw, ok := lookup(name)
		return raw, ok && len(raw) > 0 && raw[0] == '"' && isHex(asText(raw))
	})
	if !ok {
		return nil, false
	}
	b, err := hex.DecodeString(text)
	return b, err == nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func isByte(n Num) bool { return n >= 0 && n <= 0xff }

// placed is the refusal err of a scenario with the index of the step that it is of.
func placed(step int, err error) error {
	return fmt.Errorf("%w: step %d: %s", ErrScenario, step, strings.TrimPrefix(err.Error(), ErrScenario.Error()+": "))
}

// overIPMI says whether the step sends a command over IPMI.
func (st *Step) overIPMI() bool { return st.IPMI != nil || st.Wait != nil && st.Wait.IPMI != nil }

// ipmi checks a step that sends a command over IPMI.
func (c *checker) ipmi(s *IPMI) error {
	if err := numbers(s.Suite, s.NetFn, s.Command); err != nil {
		return err
	}
	if err := c.ipmiLogin(s); err != nil {
		return err
	}
	if s.Refused() {
		e := s.Expect
		switch {
		case e.Login != "refused":
			return bad("a login expected to be other than refused")
		case s.NetFn != nil, s.Command != nil, s.Data.Set, len(s.Save) > 0, e.Code != nil, e.Length != nil, e.answered(),
			len(e.At) > 0:
			return bad("a login expected to be refused beside a command or another check")
		}
		return nil
	}
	if err := c.ipmiCommand(s); err != nil {
		return err
	}
	if err := c.ipmiExpect(s.Expect); err != nil {
		return err
	}
	if err := c.saves(s.Save, ofIPMI); err != nil {
		return err
	}
	if e := s.Expect; e != nil && e.Length != nil && slices.ContainsFunc(s.Save, func(sv Save) bool {
		at, _ := Offset(sv.At)
		least := Num(1)
		if sv.Length != nil {
			least = *sv.Length
		}
		return Num(at)+least > *e.Length
	}) {
		return bad("a save of bytes past the end of the answer")
	}
	c.keep(s.Save)
	return nil
}

func (c *checker) ipmiLogin(s *IPMI) error {
	_, served := s.Cipher()
	l := s.Login
	switch {
	case !slices.Contains(c.s.Needs, NeedIPMI):
		return bad("an ipmi command in a scenario that does not need ipmi")
	case !l.Admin && (l.User == "" || l.Password == ""):
		return bad("an ipmi command of no login, or of one that is neither admin nor a user and a password")
	case !strings.Contains(l.User, "{") && len(l.User) > MaxIPMIUser,
		!strings.Contains(l.Password, "{") && len(l.Password) > MaxIPMIPassword:
		return bad("a login over its limits")
	case s.Level != "" && !slices.Contains(privileges, s.Level):
		return bad("a level that is none of callback, user, operator and administrator")
	case !served:
		return bad("a cipher suite tyto does not serve")
	}
	return c.login(l.Login)
}

func (c *checker) ipmiCommand(s *IPMI) error {
	switch {
	case s.NetFn == nil || !isByte(*s.NetFn) || !ipmi.IsRequest(uint8(*s.NetFn)): //nolint:gosec // a byte
		return bad("a netFn that no request has: it is even, and 0x00 to 0x3e")
	case s.Command == nil || !isByte(*s.Command):
		return bad("a command outside 0x00 to 0xff")
	case !s.Data.Set:
		return nil
	}
	n, err := c.bytes(s.Data.V)
	if err == nil && n > MaxIPMIData {
		return bad("data over 512 bytes")
	}
	return err
}

// bytes checks a value that is bytes in hexadecimal, and gives how many it has beside those of its placeholders.
func (c *checker) bytes(v any) (int, error) {
	s, ok := v.(string)
	b, err := hex.DecodeString(Placeholder.ReplaceAllString(s, ""))
	if !ok || err != nil || s == "" {
		return 0, bad("bytes that are not a text of hexadecimal digits, two for each")
	}
	if err := c.tmpl(s, false, false); err != nil {
		return 0, err
	}
	for _, m := range Placeholder.FindAllStringSubmatch(s, -1) {
		if !strings.HasPrefix(m[1], "$") && !c.fillsBytes(m[1]) {
			return 0, bad("a placeholder in bytes whose value is not a text of hexadecimal digits, two for each")
		}
	}
	return len(b), nil
}

// fillsBytes says whether name is a parameter that is whole bytes on every machine. A role and the root are paths.
func (c *checker) fillsBytes(name string) bool {
	of := func(p Param) bool {
		s, text := p.Scalar.(string)
		return text && isHex(s)
	}
	for _, o := range c.s.Machines {
		if p, ok := o.With[name]; ok && !of(p) {
			return false
		}
	}
	return of(c.s.With[name])
}

// answered says whether the expect has a check that only the answer of another surface or of a client can meet.
func (e *Expect) answered() bool {
	return e.Outcome != "" || e.Status != nil || e.Exit != "" || len(e.Headers) > 0 || e.Captured != nil ||
		len(e.Excludes) > 0 || len(e.Contains) > 0 || e.Golden != ""
}

// ipmiExpect checks what the answer of a command must be.
func (c *checker) ipmiExpect(e *Expect) error {
	if e == nil {
		return nil
	}
	if err := numbers(e.Code, e.Length); err != nil {
		return err
	}
	most := Num(MaxIPMIData)
	switch {
	case e.answered() || e.Login != "":
		return bad("a check that the answer of an ipmi command has nothing for")
	case e.Code == nil && e.Length == nil && len(e.At) == 0, len(e.At) > maxChecks:
		return bad("an expect of no checks, or more than allowed")
	case e.Code != nil && !isByte(*e.Code):
		return bad("a completion code outside 0x00 to 0xff")
	case e.Length != nil && (*e.Length < 0 || *e.Length > most):
		return bad("a length outside 0 to 512")
	case e.Length != nil:
		most = *e.Length
	}
	for at, t := range e.At {
		offset, ok := Offset(at)
		if !ok {
			return bad("an offset that is no whole number from 0 to 511")
		}
		n, err := c.byteTest(t)
		if err != nil {
			return err
		}
		if Num(offset+max(n, 1)) > most {
			return bad("a test of bytes past the end of the answer")
		}
	}
	return nil
}

// byteTest checks a test of bytes, and gives how many it is sure to take.
func (c *checker) byteTest(t Test) (int, error) {
	values := t.Values
	switch t.Op {
	case "same":
		if !c.saved[t.Name] {
			return 0, bad("a same of a name saved by no earlier step")
		}
	case "equal", "not":
		values = []Operand{t.Value}
	case "oneOf":
		if len(values) == 0 || len(values) > maxOneOf {
			return 0, bad("a oneOf of no values, or of more than allowed")
		}
	default:
		return 0, bad("a test that bytes do not have")
	}
	mask, err := hex.DecodeString(t.Mask)
	if err != nil {
		return 0, bad("bytes that are not a text of hexadecimal digits, two for each")
	}
	most := len(mask)
	for _, v := range values {
		n, err := c.bytes(v.V)
		if err != nil {
			return 0, err
		}
		if s, _ := v.V.(string); len(mask) > 0 && n != len(mask) && (n > len(mask) || !strings.Contains(s, "{")) {
			return 0, bad("a mask of another length than the bytes it is for")
		}
		most = max(most, n)
	}
	return most, nil
}

// ipmiSave says whether sv is a save of bytes that an answer can hold.
func ipmiSave(sv Save) bool {
	at, ok := Offset(sv.At)
	return ok && sv.Header == "" && !sv.Answer && (sv.Length == nil || *sv.Length > 0 && *sv.Length <= Num(MaxIPMIData-at))
}
