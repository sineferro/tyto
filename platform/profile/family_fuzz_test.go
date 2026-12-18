// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

// FuzzFamilyForms holds that a family is either refused in the vocabulary's words, quoting nothing it holds, or loads
// with every error head and every seeded tag rule within what a node can serve.
func FuzzFamilyForms(f *testing.F) {
	f.Add(headsFam)
	for _, heads := range []string{"{page: {value: [[X-A]], from: manual}}", "{page: {value: [['X A', b]], from: manual}}",
		"{redfish: {value: [[transfer-encoding, chunked]], from: manual}}", "{html: {value: [], from: manual}}",
		"{page: {value: [[X-A, \"b\\0\"]], from: manual}}"} {
		f.Add("defaults: {errors: {heads: " + heads + "}}\n")
		f.Add("defaults: {relays: {rly: {errors: {heads: " + heads + "}}}}\n")
	}
	for _, rule := range []string{"{digits: 12, seeded: true, inBody: header}", "{digits: 12, seeded: true, kept: true}",
		"{seeded: true}", "{digits: 65, seeded: true}", "{digits: 65}", "{digits: 12, inBody: bare}"} {
		f.Add("defaults: {bodies: {etag: {value: " + rule + ", from: manual}}}\n")
		f.Add("defaults: {relays: {rly: {bodies: {etag: {value: " + rule + ", from: manual}}}}}\n")
	}
	f.Add(strings.TrimPrefix(withIPMI(ipmiWhole), head))
	f.Add(strings.TrimPrefix(withIPMI(oemRows(oemWhole)), head))
	for _, c := range oemRefusals {
		f.Add(strings.TrimPrefix(withIPMI(oemRows(c.rows)), head))
	}
	for _, c := range ipmiRefusals {
		f.Add(strings.TrimPrefix(withIPMI(c.keys), head))
	}
	f.Fuzz(func(t *testing.T, body string) {
		table, err := famOf(head + body)
		if err != nil {
			said, ok := strings.CutPrefix(fmt.Sprint(err), "profile: family fam.yaml ")
			if !ok || !contains(vocabulary, said) {
				t.Fatalf("refused as %q, which is not of the vocabulary", err)
			}
			return
		}
		p := table.Defaults["fam"]
		errs, etags := []profile.Errors{p.Errors}, []profile.ETag{p.Bodies.ETag.V}
		for _, r := range p.Relays {
			errs, etags = append(errs, r.Errors), append(etags, r.Bodies.ETag.V)
		}
		for _, e := range etags {
			if e.Seeded && (e.Kept || e.Digits < 1 || e.Digits > 64) {
				t.Fatalf("loaded the seeded rule %+v", e)
			}
		}
		for _, es := range errs {
			for form, h := range es.Heads {
				if len(h.V) > 64 {
					t.Fatalf("loaded a %s head of %d headers", form, len(h.V))
				}
				for _, x := range h.V {
					if len(x) != 2 || x[0] == "" || strings.ContainsAny(x[0]+x[1], "\r\n\x00") {
						t.Fatalf("loaded a %s head holding a header that is not a name and a value on one line", form)
					}
					switch strings.ToLower(x[0]) {
					case "transfer-encoding", "etag", "allow", "link":
						t.Fatalf("loaded a %s head stating %s", form, x[0])
					}
				}
			}
		}
	})
}
