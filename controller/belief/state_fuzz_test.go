// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/tyto/controller/belief"
)

// FuzzState holds the state reader to its form: what it refuses it refuses in fixed words, and a state it reads and a
// wrapper takes saves and reads back the same once loaded.
func FuzzState(f *testing.F) {
	good := `{"now":"2026-03-04T05:06:07Z","attempts":{"boot-order":1,"settings":1},"dropped":0,"overflow":0,` +
		`"armed":[{"id":1,"effect":"boot-order","count":1,"after":0,"for":0,"added":"2026-03-04T05:06:07Z","applied":1}],` +
		`"deferred":[{"id":2,"effect":"boot-order","until":"dc-cycle","at":"2026-03-04T05:06:07Z",` +
		`"act":{"boot-order":{"computer":"host","entries":["b","a"]}},"targets":["host.boot-order"]}],` +
		`"overlay":[{"key":"host.boot-order","text":"[\"b\",\"a\"]","validity":"valid","gone":false,"entry":2,` +
		`"cause":{"id":1,"effect":"boot-order","outcome":"deferred","by":"act","at":"2026-03-04T05:06:07Z"}}],` +
		`"refused":[]}`
	for _, s := range []string{good,
		strings.Replace(good, `{"boot-order":{"computer":"host","entries":["b","a"]}}`,
			`{"boot":{"computer":"host","target":"Pxe","mode":"","next":"","continuous":false,"disabled":false,`+
				`"order":null}}`, 1),
		strings.Replace(good, `"dropped":0,`, ``, 1),
		strings.Replace(good, `"key":"`, `"key":"?`, 1),
		strings.Replace(good, `"act":{`, `"act":{"reset":{"target":"host","class":"dc-cycle"},`, 1),
		strings.Replace(good, `"act":{"boot-order":{"computer":"host","entries":["b","a"]}}`,
			`"act":{"reset":{"target":"host","class":"dc-cycle","forced":true}}`, 1),
		strings.Replace(good, `"act":{"boot-order":{"computer":"host","entries":["b","a"]}}`,
			`"act":{"choose":{"component":"card","choice":"mode","slot":"pending","value":"Plain"}}`, 1),
		strings.Replace(good, `"act":{"boot-order":{"computer":"host","entries":["b","a"]}}`, `"act":{"choose-all":{"choices":[`+
			`{"component":"card","choice":"mode","slot":"pending","value":"Plain"}]}}`, 1),
		`{}`, `[]`, ``,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		st, err := belief.Read(jsonwalk.New(b))
		if err != nil {
			if st != nil || !errors.Is(err, belief.ErrState) {
				t.Fatalf("a refused state read as %+v, %v", st, err)
			}
			return
		}
		w := worldOf(t, "s", stateRules()...)
		if w.b.Check(st) != nil {
			return
		}
		w.b.Load(st)
		once, err := w.b.Save()
		if err != nil {
			t.Fatal(err)
		}
		if once == nil {
			return
		}
		again, err := belief.Read(jsonwalk.New(once))
		if err != nil || w.b.Check(again) != nil {
			t.Fatalf("a saved state does not read back: %v", err)
		}
		w.b.Load(again)
		if twice, err := w.b.Save(); err != nil || string(twice) != string(once) {
			t.Fatalf("a state saved %s, then %s", once, twice)
		}
	})
}
