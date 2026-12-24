// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/generate"
)

// A write gives a resource a fresh ETag in the form its family states for the controller that answers it. That tag
// must still tell the controller apart, or every answer after the first write is told as no controller's.
func TestFreshTagsKeepTheirController(t *testing.T) {
	t.Parallel()
	machines.Each(t, nil, func(t *testing.T, m *machines.M) {
		table := m.Families(t)
		family := m.Machine.Family
		fp := table.Rules[family].Fingerprint
		if len(fp.Controllers) == 0 {
			return
		}
		profiles := []profile.Profile{table.Defaults[family]}
		for k, p := range table.Images {
			if k.Family == family {
				profiles = append(profiles, p)
			}
		}
		checked := 0
		for _, r := range machines.Records(m.Expanded(t)) {
			at := etagAt(r.Headers)
			if r.Status != 200 || at < 0 {
				continue
			}
			id := answerer.Answering(fp, r.Headers)
			if id == answerer.Unknown {
				continue
			}
			for _, p := range profiles {
				form := generate.Bodies(p, string(id)).ETag.V
				if form.Digits == 0 {
					continue
				}
				fresh := append([]answerer.Header(nil), r.Headers...)
				fresh[at].Value = form.Tag(nil, "", fresh[at].Value, r.Body, []byte(`{"Written":true}`))
				if got := answerer.Answering(fp, fresh); got != id {
					t.Errorf("%s: a fresh tag %s in the form %+v is told as %q, want %q", r.Path, fresh[at].Value, form,
						got, id)
				}
				checked++
			}
		}
		if checked == 0 {
			t.Error("no answer of a fingerprinted family was checked")
		}
	})
}

// etagAt is where headers hold an ETag, or -1.
func etagAt(headers []answerer.Header) int {
	for i, h := range headers {
		if h.Name == "ETag" {
			return i
		}
	}
	return -1
}
