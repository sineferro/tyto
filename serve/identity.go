// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/yamlfile"
)

var identityLimits = yamlfile.Limits{Bytes: 1 << 20, Files: 1, Total: 1 << 20, Nodes: 1 << 16, Width: 512, Depth: 8,
	KeyWork: 1 << 20}

// identityFile is the numbers that the file at path states, by the number of the node, the part and the name of the number. No
// refusal quotes a value.
func identityFile(path string) (map[int]map[string]map[string]string, error) {
	data, err := yamlfile.ReadFile(path, identityLimits.Bytes)
	if err != nil {
		return nil, exit.Usagef("--identity names no readable file of at most 1 MiB")
	}
	out, err := statedIn(data)
	if err != nil {
		return nil, exit.Usagef("--identity: %w", err)
	}
	return out, nil
}

// statedIn reads each number as the file writes it, so that one of digits alone needs no quotes to keep its zeros.
func statedIn(data []byte) (map[int]map[string]map[string]string, error) {
	doc, err := yamlfile.New(identityLimits).Parse(data)
	if err != nil {
		return nil, fmt.Errorf("the file %w", err)
	}
	nodes := valued(doc.Content[0], "nodes")
	if nodes == nil || len(doc.Content[0].Content) != 2 {
		return nil, fmt.Errorf("the file is one mapping, nodes, of what is stated of each node by its number")
	}
	out := map[int]map[string]map[string]string{}
	err = entries(nodes, yaml.MappingNode, func(number, parts *yaml.Node) error {
		n, _ := strconv.Atoi(number.Value)
		if n < 1 || strconv.Itoa(n) != number.Value {
			return fmt.Errorf("line %d: a node is named by its number, from 1", number.Line)
		}
		out[n] = map[string]map[string]string{}
		return entries(parts, yaml.MappingNode, func(part, numbers *yaml.Node) error {
			out[n][part.Value] = map[string]string{}
			return entries(numbers, yaml.ScalarNode, func(name, text *yaml.Node) error {
				out[n][part.Value][name.Value] = text.Value
				return nil
			})
		})
	})
	return out, err
}

// entries calls f for each key of the mapping m and what is there, which is of the kind of and not null.
func entries(m *yaml.Node, of yaml.Kind, f func(key, value *yaml.Node) error) error {
	if m.Kind != yaml.MappingNode || len(m.Content) == 0 {
		return fmt.Errorf("line %d: a mapping with at least one entry belongs here", m.Line)
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		key, value := m.Content[i], m.Content[i+1]
		if value.Kind != of || value.Tag == "!!null" {
			return fmt.Errorf("line %d: the entry has no value of its kind: a node has parts, a part has numbers, and a "+
				"number is a text", key.Line)
		}
		if err := f(key, value); err != nil {
			return err
		}
	}
	return nil
}
