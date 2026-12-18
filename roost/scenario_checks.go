// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"go.yaml.in/yaml/v3"
)

// UnmarshalYAML reads the name of a check of the scenario, or an expect written out. It takes the decoder's own
// unmarshal, not a node, because a node decodes without the reader's refusal of unknown keys.
func (e *Expect) UnmarshalYAML(unmarshal func(any) error) error {
	var v any
	if err := unmarshal(&v); err != nil {
		return err
	}
	if s, ok := v.(string); ok {
		*e = Expect{use: s}
		return nil
	}
	type plain Expect
	return unmarshal((*plain)(e))
}

// checksFit bounds the text of the scenario's checks before they are decoded.
func checksFit(doc *yaml.Node) error {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "checks" && checkBytes(root.Content[i+1]) > maxCheckBytes {
			return bad("checks over 16 KiB")
		}
	}
	return nil
}

// checkBytes is the bytes of the text of a tree.
func checkBytes(n *yaml.Node) int {
	total := len(n.Value)
	for _, c := range n.Content {
		total += checkBytes(c)
	}
	return total
}

// expand puts the checks and the shorthand of the scenario in place, so that what is read is the long form: each step
// of one request a session, each use of a check the check, and no check left.
func (c *checker) expand() error {
	s := c.s
	if s.Checks != nil && (len(s.Checks) == 0 || len(s.Checks) > maxNamedChecks) {
		return bad("checks of none, or more than allowed, or one not named as a name")
	}
	for n, e := range s.Checks {
		switch {
		case !name.MatchString(n):
			return bad("checks of none, or more than allowed, or one not named as a name")
		case e.use != "":
			return bad("a check that names another check")
		}
	}
	used := make(map[string]bool, len(s.Checks))
	for _, steps := range [][]Step{s.Require, s.Steps} {
		for i := range steps {
			st := &steps[i]
			if r := st.Request; r != nil {
				if st.Session != nil {
					return bad("a step of no kind, or of more than one")
				}
				st.Session, st.Request = &Session{Login: r.Login, Requests: []Request{r.Request}}, nil
			}
			for _, e := range uses(st) {
				if err := c.use(e, used); err != nil {
					return err
				}
			}
		}
	}
	if len(used) != len(s.Checks) {
		return bad("a check that no expect names")
	}
	s.Checks = nil
	return nil
}

// uses are the places a step holds an expect, those of the kinds a step may not have beside its own among them, so
// that such a step is refused for its kinds and not for a check it seems to leave unused.
func uses(st *Step) []**Expect {
	var out []**Expect
	if st.Session != nil {
		for i := range st.Session.Requests {
			out = append(out, &st.Session.Requests[i].Expect)
		}
	}
	if st.Client != nil {
		out = append(out, &st.Client.Expect)
	}
	if st.IPMI != nil {
		out = append(out, &st.IPMI.Expect)
	}
	if w := st.Wait; w != nil {
		out = append(out, &w.Expect)
		if w.Request != nil {
			out = append(out, &w.Request.Expect)
		}
		if w.IPMI != nil {
			out = append(out, &w.IPMI.Expect)
		}
	}
	return out
}

// use puts the check an expect names in its place.
func (c *checker) use(p **Expect, used map[string]bool) error {
	e := *p
	if e == nil || e.use == "" {
		return nil
	}
	chk, ok := c.s.Checks[e.use]
	if !ok {
		return bad("an expect that names a check the scenario does not define")
	}
	used[e.use] = true
	*p = &chk
	return nil
}
