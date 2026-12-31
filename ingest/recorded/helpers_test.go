// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	_ "github.com/sineferro/libhootl/redact/credential/credentialtest" // makes the keys of captures cheap
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

const (
	levelsOne = "$expand=.($levels=1)"
	levelsTwo = "$expand=.($levels=2)"
)

// notFoundBody is a synthetic Redfish not-found error.
var notFoundBody = []byte(`{"error":{"code":"Base.1.4.0.GeneralError","message":"Synthetic.",` +
	`"@Message.ExtendedInfo":[{"MessageId":"Base.1.4.ResourceNotFound","Severity":"Critical","Resolution":"None.",` +
	`"Message":"Synthetic.","MessageArgs":[],"RelatedProperties":[]}]}}`)

func importedAs(t *testing.T, dir, family string, table profile.Table) *importer.Store {
	t.Helper()
	s, _, err := importer.Import(dir, importer.Options{Family: family, Families: table})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return s
}

// storeOf is the sanitized capture directory of m, imported as m's family.
func storeOf(t *testing.T, m *machines.M, form fixtures.Form) *importer.Store {
	t.Helper()
	dir := fixtures.SanitizedTree(t, form, m.Tree(t), fixtures.Tree{Seed: 7, Now: machines.Crawled}).Dir
	return importedAs(t, dir, m.Machine.Family, m.Families(t))
}

// redumped is the capture directory at path with its records as edit leaves them, each Content-Length set to its body's.
func redumped(t *testing.T, path string, edit func([]answerer.Record) []answerer.Record) string {
	t.Helper()
	read, err := fixtures.ReadCrawl(path)
	testkit.Must(t, err)
	recs := edit(read)
	for i := range recs {
		recs[i].Headers = slices.Clone(recs[i].Headers)
		for j, h := range recs[i].Headers {
			if strings.EqualFold(h.Name, "Content-Length") {
				recs[i].Headers[j].Value = fmt.Sprint(len(recs[i].Body))
			}
		}
	}
	return admitted.Dumped(t, recs)
}

// recordAt is the index of the record at p.
func recordAt(t *testing.T, recs []answerer.Record, p string) int {
	t.Helper()
	i := slices.IndexFunc(recs, func(r answerer.Record) bool { return r.Path == p })
	if i < 0 {
		t.Fatalf("the dump holds no record at %s", p)
	}
	return i
}

// relayIDOf is the id of the controller m's family relays.
func relayIDOf(t testing.TB, m *machines.M) answerer.ID {
	t.Helper()
	return answerer.ID(m.RelayID(t))
}

// notReadyOf is the not-ready answer the machine's family gives its relay.
func notReadyOf(t testing.TB, m *machines.M) []byte {
	t.Helper()
	p, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	body := p.Relays[string(relayIDOf(t, m))].NotReady.V
	if body == "" {
		t.Fatalf("the family %s gives its relay no not-ready answer", m.Machine.Family)
	}
	return []byte(body)
}
