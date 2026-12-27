// SPDX-License-Identifier: BSD-3-Clause

package guestfile

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/yamlfile"
)

var (
	// ErrPart is a part that the platform does not have.
	ErrPart = errors.New("no part of the platform's hardware.yaml")
	// ErrRoost is a roost that does not say what a file needs, or says what the file has no form for.
	ErrRoost = errors.New("the roost does not give the file")
	// ErrGiven is a text of the user's that cannot be put into a file.
	ErrGiven = errors.New("what is given cannot be put into the file")
)

// Machine is what a file is made of.
type Machine struct {
	Tree, Bundle string // where it is from, for the reader of the file
	Hardware     *platform.Hardware
	PCI          *platform.PCILayout // of the guest's computer; nil where the roost has none
	// Tells says whether the state port can tell the guest of a key, and Text is what it tells at the machine's start, "" for
	// nothing.
	Tells func(statekey.Key) bool
	Text  func(statekey.Key) string
}

// functions are those of part that are no bridge, the lowest address first.
func (m *Machine) functions(part string) []platform.PCIFunction {
	var out []platform.PCIFunction
	if m.PCI == nil {
		return nil
	}
	for _, f := range m.PCI.Functions {
		if f.Part == part && !f.Class.Bridge() {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b platform.PCIFunction) int { return a.Address.Compare(b.Address) })
	return out
}

// MaxGiven is the most bytes of a text that a user gives.
const MaxGiven = 1 << 20

var limits = yamlfile.Limits{Bytes: MaxGiven, Nodes: 1 << 16, Width: 1 << 12, Depth: 32, KeyWork: 1 << 24}

// with is the mapping that own encodes to, with what the text given has besides. A member that both have is refused, but for a
// mapping, whose own members are put together: the roost is where the machine is described. The values given stay as they are
// written, as those of NVML have numbers that no decoder would write the same.
func with(own any, given []byte) (*yaml.Node, error) {
	var root yaml.Node
	if err := root.Encode(own); err != nil {
		return nil, err
	}
	if len(given) == 0 {
		return &root, nil
	}
	doc, err := yamlfile.New(limits).Parse(given)
	if err != nil {
		return nil, fmt.Errorf("%w: it %w", ErrGiven, err)
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: it is no mapping", ErrGiven)
	}
	spellNulls(doc)
	return &root, join(&root, doc.Content[0], "")
}

// spellNulls writes out each null that is written as nothing, which the encoder makes an empty text of within braces.
func spellNulls(n *yaml.Node) {
	if yamlfile.IsNull(n) {
		n.Value = "null"
	}
	for _, c := range n.Content {
		spellNulls(c)
	}
}

func join(own, given *yaml.Node, at string) error {
	for key, value := range yamlfile.Pairs(given) {
		has := yamlfile.Below(own, key.Value)
		switch {
		case has == nil:
			own.Content = append(own.Content, key, value)
		case has.Kind != yaml.MappingNode || value.Kind != yaml.MappingNode:
			return fmt.Errorf("%w: line %d: %s/%s comes from the roost", ErrGiven, key.Line, at, key.Value)
		default:
			if err := join(has, value, at+"/"+key.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

// needs refuses a file without a text at the place that keys lead to.
func needs(root *yaml.Node, why string, keys ...string) error {
	if n := yamlfile.Below(root, keys...); n == nil || n.Kind != yaml.ScalarNode || n.Value == "" || yamlfile.IsNull(n) {
		return fmt.Errorf("%w: /%s is needed, and %s", ErrRoost, strings.Join(keys, "/"), why)
	}
	return nil
}

// text is the file, with the lines of notes before it.
func text(root *yaml.Node, notes ...string) ([]byte, error) {
	var b bytes.Buffer
	for _, n := range notes {
		b.WriteString("# " + n + "\n")
	}
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (m *Machine) from(command string) string {
	return fmt.Sprintf("Made by tyto roost %s of %s at the bundle %s. Make it again rather than edit it.", command, m.Tree,
		m.Bundle)
}

var numbered = regexp.MustCompile(`^(.*?)([0-9]*)$`)

// byNumber orders names by the number at their end, so that link10 comes after link9.
func byNumber(a, b string) int {
	x, y := numbered.FindStringSubmatch(a), numbered.FindStringSubmatch(b)
	m, n := strings.TrimLeft(x[2], "0"), strings.TrimLeft(y[2], "0")
	return cmp.Or(cmp.Compare(x[1], y[1]), cmp.Compare(len(m), len(n)), cmp.Compare(m, n), cmp.Compare(a, b))
}
