// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
)

// ipmiOriginal is the original a field of an IPMI dump holds, by its name, when it holds one.
func (c *collector) ipmiOriginal(name, value string) (identity.Original, bool) {
	class, _ := ipmiClass(name)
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

// ipmi collects the originals the fields of the dumps hold, and the shapes the tables' rows hold, in file order.
func (c *collector) ipmi(files []ipmiFile) error {
	for _, f := range files {
		table := slices.Contains(ipmiTables, f.name)
		for line := range strings.SplitSeq(f.text, "\n") {
			if table {
				if err := c.shapes(line, false, true); err != nil {
					return err
				}
				for _, o := range freeText(line) {
					if err := c.addUnskipped(o); err != nil {
						return err
					}
				}
				continue
			}
			if name, value, ok := ipmiField(line); ok {
				if o, isOriginal := c.ipmiOriginal(name, value); isOriginal {
					if err := c.addUnskipped(o); err != nil {
						return err
					}
				}
			}
			if err := c.shapes(line, false, false); err != nil {
				return err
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
		table := slices.Contains(ipmiTables, f.name)
		lines := strings.Split(f.text, "\n")
		for i, l := range lines {
			if name, value, ok := ipmiField(l); ok && !table && value != "" && !credential.Marked(value) {
				if class, _ := ipmiClass(name); class == identity.Secret {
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
		table := slices.Contains(ipmiTables, f.name)
		for i, line := range strings.Split(f.text, "\n") {
			w := where{file: f.name, path: []string{at(i)}}
			if name, _, ok := ipmiField(line); ok && !table {
				if _, known := ipmiClass(name); !known {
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
