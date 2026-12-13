// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/ipmi"
	"github.com/sineferro/tyto/internal/identity"
)

// ipmiOriginal is the original a field of an IPMI dump holds, by its name, when it holds one.
func (c *collector) ipmiOriginal(name, value string) (identity.Original, bool) {
	class, _ := ipmi.Class(name)
	o := identity.Original{Class: class, Value: value}
	switch class {
	case identity.Serial:
		return o, value != "" && !c.set.Skip(identity.Serial, value)
	case identity.Secret:
		// A secret is redacted in its field; only a strong one is swept where else it stands, and a redaction is none.
		return o, strong(value, c.vocab) && !credential.Marked(value)
	}
	return o, class.Known() && class.Admits(value)
}

// ipmi collects the originals the fields of the dumps hold, and the shapes the event log's and the tables' rows
// hold, in file order.
func (c *collector) ipmi(files []ipmiFile) error {
	for _, f := range files {
		table := slices.Contains(ipmi.Tables, f.name)
		for line := range strings.SplitSeq(f.text, "\n") {
			var found []identity.Original
			switch name, value, ok := ipmi.Field(line); {
			case f.name == "sel" || table:
				found = freeText(line)
				if err := c.shapes(line, false, true); err != nil {
					return err
				}
			case ok:
				if o, isOriginal := c.ipmiOriginal(name, value); isOriginal {
					found = append(found, o)
				}
			}
			for _, o := range found {
				if err := c.addUnskipped(o); err != nil {
					return err
				}
			}
			if f.name != "sel" && !table {
				if err := c.shapes(line, false, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// writeIPMI writes each dump to dir with every line swept and each secret field's value redacted, so a line with
// nothing to replace is as it was; it returns the lines written.
func writeIPMI(dir string, files []ipmiFile, p *plan, w *written) ([]ipmiFile, error) {
	var out []ipmiFile
	for _, f := range files {
		table := slices.Contains(ipmi.Tables, f.name)
		lines := strings.Split(f.text, "\n")
		for i, l := range lines {
			if name, value, ok := ipmi.Field(l); ok && !table && value != "" && !credential.Marked(value) {
				if class, _ := ipmi.Class(name); class == identity.Secret {
					pos := strings.IndexByte(l, ':') + 1
					pos += strings.Index(l[pos:], value)
					l = l[:pos] + redaction(len(value)) + l[pos+len(value):]
					w.redacted++
				}
			}
			lines[i] = p.field(w, f.name, []string{at(i)}, l, false)
		}
		text := strings.Join(lines, "\n")
		if err := atrest.WriteFile(filepath.Join(dir, f.name), []byte(text)); err != nil {
			return nil, err
		}
		out = append(out, ipmiFile{f.name, text})
	}
	return out, nil
}

// scanIPMI is the residual scan of the dumps written.
func scanIPMI(files []ipmiFile, deny []string, waivers []Waiver, opts scanOptions) (*scanResult, error) {
	s, err := newScanner(opts, deny)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		table := slices.Contains(ipmi.Tables, f.name)
		for i, line := range strings.Split(f.text, "\n") {
			w := where{file: f.name, path: []string{at(i)}}
			if name, _, ok := ipmi.Field(line); ok && !table {
				if _, known := ipmi.Class(name); !known {
					if err := s.add(w.file, w.path, nil, 0, 0, "field", kindNotice,
						"the field is not one known to hold no identifier: review it"); err != nil {
						return nil, err
					}
				}
			}
			if err := s.text(w, line, textOpts{shapes: true}); err != nil {
				return nil, err
			}
		}
	}
	return s.done(waivers)
}
