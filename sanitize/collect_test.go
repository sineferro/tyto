// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

// A matcher's finding is a value of its class only where the class admits it: a MAC of mixed separators is no MAC.
func TestShapesAdmitOnlyTheirClass(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"seen 02:00:00:a1:b2:c3 here": true, "seen 02-00-00-a1-b2:c3 here": false} {
		c := newCollector(baseSet(t, base), nil)
		if err := c.shapes(text, false, true); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(c.list, func(o identity.Original) bool { return o.Class == identity.MAC })
		if got != want {
			t.Errorf("%q: a MAC collected is %v, want %v (%v)", text, got, want, c.list)
		}
	}
}

// A field's shapes are left to the scan of the output, but for those in a pseudonym's marked form, which it would
// not report: a field collects them alone, a bare MAC included.
func TestFieldCollectsMarked(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"node 0E:11:22:5A:44:57": true, "node 0E11225A4457": true,
		"node 0E:11:22:5B:44:57": false} {
		c := newCollector(baseSet(t, base), nil)
		if err := c.field(text); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(c.list, func(o identity.Original) bool { return o.Class == identity.MAC })
		if got != want {
			t.Errorf("%q: a MAC collected is %v, want %v (%v)", text, got, want, c.list)
		}
	}
}

// A line of a dump that is no row and no field of a class is left to the scan of the output, but for the shapes
// in a pseudonym's marked form.
func TestIPMILineCollectsMarked(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"Peer Link : 0E:11:22:5A:44:5A": true, "Peer Link : 0E:11:22:5B:44:5A": false} {
		c := newCollector(baseSet(t, base), nil)
		if err := c.ipmi([]ipmiFile{{"lan", text}}); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(c.list, func(o identity.Original) bool { return o.Class == identity.MAC })
		if got != want {
			t.Errorf("%q: a MAC collected is %v, want %v (%v)", text, got, want, c.list)
		}
	}
}

// A line of base64 in a certificate that starts with two slashes is no share, its lines parted by newlines or by
// blanks: nothing in it is collected. A share at a line's start outside one is.
func TestPEMLineIsNoShare(t *testing.T) {
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	const pem = "-----BEGIN CERTIFICATE-----\nMIIBSDCB76ADAgECAgFNMAoGCCqGSM49BAMCMC4x\n//3tIIr8oe/Rk+Zq0w9Lx2\n" +
		"-----END CERTIFICATE-----\n"
	for text, want := range map[string]bool{pem: false, strings.ReplaceAll(pem, "\n", " "): false,
		"mount //rvsmbhost96/share": true, "mount failed:\n//host.example/share": true} {
		c := newCollector(baseSet(t, base), nil)
		if err := c.field(text); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(c.list, func(o identity.Original) bool { return o.Class == identity.Name })
		if got != want {
			t.Errorf("%q: a name collected is %v, want %v (%v)", text, got, want, c.list)
		}
	}
}

func scanned(t *testing.T, body string) (*collector, error) {
	t.Helper()
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	c := newCollector(baseSet(t, base), nil)
	_, err = c.scan(c.set, "", []byte(body), 0)
	return c, err
}

func macs(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, " 02:00:00:a1:b2:%02x", i)
	}
	return b.String()
}

// A string a member of the vocabulary holds alone still has its shapes collected: the rule keeps no identifier of it.
func TestVocabularyStringShapes(t *testing.T) {
	for body, want := range map[string]bool{`{"Manufacturer": "Rvco 02:00:00:a1:b2:c3"}`: true,
		`{"Manufacturer": "Rvco"}`: false} {
		c, err := scanned(t, body)
		if err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(c.list, func(o identity.Original) bool { return o.Class == identity.MAC })
		if got != want {
			t.Errorf("%s: a MAC collected is %v, want %v", body, got, want)
		}
	}
}

// What a body's strings give is held back until its rules' finds are in, and counts against the bounds while it is,
// so a body that passes them is refused before anything is added, as holding it would be refused.
func TestPendingBound(t *testing.T) {
	body := `{"Description": "` + macs(40) + `"}`
	t.Run("a body within the bounds gives each original", func(t *testing.T) {
		c, err := scanned(t, body)
		if err != nil || len(c.list) != 40 || c.pending != 0 || c.pendingBytes != 0 {
			t.Errorf("%d originals, %d and %d bytes pending, error %v; want 40, none pending and no error",
				len(c.list), c.pending, c.pendingBytes, err)
		}
	})
	tenBytes := 10 * len("02:00:00:a1:b2:00")
	for name, limit := range map[string][2]int{"originals": {10, maxValueBytes}, "bytes": {maxValues, tenBytes}} {
		t.Run("a body past the bound of "+name+" is refused before any is added", func(t *testing.T) {
			was, wasBytes := valueLimit, valueByteLimit
			valueLimit, valueByteLimit = limit[0], limit[1]
			defer func() { valueLimit, valueByteLimit = was, wasBytes }()
			c, err := scanned(t, body)
			if !errors.Is(err, errTooMany) || len(c.list) != 0 || c.pending > 10 {
				t.Errorf("error %v with %d added and %d pending; want too many, none added and at most 10 pending",
					err, len(c.list), c.pending)
			}
		})
	}
}

// An original queued twice is queued once, shaped only if each time was, as adding it each time leaves it.
func TestQueueTwice(t *testing.T) {
	o := identity.Original{Class: identity.IP, Value: "203.0.113.17"}
	for name, c := range map[string]struct {
		shaped []bool
		want   bool
	}{"as shaped both times": {[]bool{true, true}, true}, "as shaped then not": {[]bool{true, false}, false},
		"as not then shaped": {[]bool{false, true}, false}} {
		t.Run(name, func(t *testing.T) {
			col, _ := scanned(t, `{}`)
			var b batch
			for _, s := range c.shaped {
				if err := b.queue(col, o, s); err != nil {
					t.Fatal(err)
				}
			}
			if len(b.list) != 1 || col.pending != 1 {
				t.Fatalf("%d held and %d pending, want one", len(b.list), col.pending)
			}
			if err := col.flush(&b); err != nil {
				t.Fatal(err)
			}
			if col.shapedIP[o] != c.want || len(col.list) != 1 || col.pending != 0 {
				t.Errorf("shaped %v with %d added and %d pending; want %v, one and none", col.shapedIP[o], len(col.list),
					col.pending, c.want)
			}
		})
	}
}

// Strong URL values count against the collected bytes as they are read, so past the bound they refuse the run; weak
// ones are only redacted where they stand, and count for nothing.
func TestURLValueBytes(t *testing.T) {
	const each = 128
	body := func(unit string) string {
		var b strings.Builder
		for i := range 4 {
			b.WriteString("http://rvcap.example/?k=" + strings.Repeat(unit, each/2)[1:] + string(rune('b'+i)) + " ")
		}
		return `{"Description": "` + b.String() + `"}`
	}
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	vocab, err := rules.Shipped()
	if err != nil {
		t.Fatal(err)
	}
	was := valueByteLimit
	valueByteLimit = 4 * each * 9 / 10
	defer func() { valueByteLimit = was }()
	for unit, want := range map[string]error{"a1": errTooMany, "aa": nil} {
		c := newCollector(baseSet(t, base), vocab)
		if _, err := c.scan(c.set, "", []byte(body(unit)), 0); err != nil {
			t.Fatal(err)
		}
		if err := c.addSecrets(); !errors.Is(err, want) || want == nil && len(c.secrets) != 0 {
			t.Errorf("four values of %q: error %v, %d taken as secrets; want %v", unit, err, len(c.secrets), want)
		}
	}
}
