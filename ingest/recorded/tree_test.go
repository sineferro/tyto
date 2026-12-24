// SPDX-License-Identifier: BSD-3-Clause

package recorded

import (
	"bytes"
	"iter"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
)

// withFailures is the machine's records with failures added, each a 404 at its path with its body and head.
func withFailures(t *testing.T, m *machines.M, failures ...answerer.Record) *importer.Store {
	t.Helper()
	dump := redumped(t, m.Capture(t, fixtures.CrawlDir, m.Tree(t)), func(recs []answerer.Record) []answerer.Record {
		for _, f := range failures {
			f.Status = 404
			f.Headers = append(f.Headers, answerer.Header{Name: "Content-Length"})
			recs = append(recs, f)
		}
		return recs
	})
	return importedAs(t, dump, m.Machine.Family, m.Families(t))
}

func failing(path, body string, hs ...string) answerer.Record {
	r := answerer.Record{Path: path, Body: []byte(body)}
	for i := 0; i < len(hs); i += 2 {
		r.Headers = append(r.Headers, answerer.Header{Name: hs[i], Value: hs[i+1]})
	}
	return r
}

func TestOwner(t *testing.T) {
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		s := withFailures(t, m)
		relayed, native := m.Relayed(0), m.System()
		t.Run("a path is walked no deeper than the deepest captured path, however long it is", func(t *testing.T) {
			tr := New(s)
			long := relayed + strings.Repeat("/a", 32<<10)
			c, steps := tr.walk(long)
			if c != relayIDOf(t, m) || steps > tr.depth+1 || tr.depth == 0 || len(long) < 64<<10 {
				t.Errorf("a %d-byte path under the relay: %q in %d steps, want the relayed controller within %d", len(long), c,
					steps, tr.depth+1)
			}
			if c, steps := tr.walk(native); c != answerer.BMC || steps != 1 {
				t.Errorf("a captured path: %q in %d steps, want the BMC at once", c, steps)
			}
			if c, _ := tr.walk("no-slash" + strings.Repeat("x", 64<<10)); c != answerer.BMC {
				t.Errorf("a path under nothing: %q, want the BMC", c)
			}
		})
		t.Run("a failure's head names its controller where its marks agree, else its ancestor does", func(t *testing.T) {
			bmcHead := failing(relayed+"/NotReady", `{"error":{}}`, "Content-Type", "application/json; charset=UTF-8")
			undecided := failing(relayed+"/Gone", "")
			tr := New(withFailures(t, m, bmcHead, undecided))
			if tr.Owner(bmcHead.Path) != answerer.BMC || tr.Owner(undecided.Path) != relayIDOf(t, m) {
				t.Errorf("owners %q and %q, want the BMC by its head and the relayed controller by its ancestor",
					tr.Owner(bmcHead.Path), tr.Owner(undecided.Path))
			}
			if _, ok := tr.Source(answerer.BMC).Captured(bmcHead.Path); !ok {
				t.Error("the BMC does not answer the failure its head names it for")
			}
			if _, ok := tr.Source(relayIDOf(t, m)).Captured(undecided.Path); !ok {
				t.Error("the relayed controller does not answer the undecided failure under its tree")
			}
		})
	})
}

// The failures sit at paths that sort before the crawl's own seeds, whose absent answers are failures too.
func TestExample(t *testing.T) {
	named := failing("/AAA", "<p>/AAA is not here</p>", "Content-Type", "text/html")
	described := failing("/AAB", "<p>gone</p>", "ETag", `"1"`, "Content-Type", "text/html", "Link", "<x>",
		"Allow", "GET")
	empty := failing("/AAC", "", "Allow", "GET")
	object := failing("/AAD", `{"error":{"code":"x"}}`, "Content-Type", "application/json", "ETag", `"2"`)
	machines.Each(t, nil, func(t *testing.T, m *machines.M) {
		tr := New(withFailures(t, m, named, described, empty, object))
		ex, ok := tr.Source(answerer.BMC).Example(profile.Page)
		if !ok || string(ex.Body) != "<p>gone</p>" || len(ex.Header) != 2 || ex.Header[0].Name != "Content-Type" {
			t.Fatalf("the page example is %q with head %v (%v), want the first page that names no path of its own, "+
				"without the headers of its one resource", ex.Body, ex.Header, ok)
		}
		coded := New(deflated{withFailures(t, m, described)})
		if ex, _ := coded.Source(answerer.BMC).Example(profile.Page); ex.Coding != "deflate" {
			t.Errorf("the page example is in coding %q, want the one its failure came in", ex.Coding)
		}
		for _, f := range []profile.Form{profile.Page, profile.Empty, profile.Redfish} {
			ex, ok := tr.Source(answerer.BMC).Example(f)
			if !ok {
				t.Fatalf("no example of form %v", f)
			}
			for _, h := range ex.Header {
				if n := strings.ToLower(h.Name); n == "etag" || n == "link" || n == "allow" {
					t.Errorf("form %v: the example's head keeps %s, which described one resource", f, h.Name)
				}
			}
		}
	})
}

// deflated is a capture whose failures each came deflate-coded.
type deflated struct{ *importer.Store }

func (d deflated) Failures() []importer.Resource {
	fs := d.Store.Failures()
	for i := range fs {
		fs[i].Coding = "deflate"
	}
	return fs
}

// counted is a capture that counts how often its resources are read whole.
type counted struct {
	*importer.Store
	reads int
}

func (c *counted) Lent() iter.Seq[importer.Resource] {
	c.reads++
	return c.Store.Lent()
}

// Each read of a replica's resources rewrites every body, so a tree reads them once however many controllers it serves.
func TestHeads(t *testing.T) {
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		s := &counted{Store: withFailures(t, m)}
		tr := New(s)
		for _, c := range []answerer.ID{answerer.BMC, relayIDOf(t, m), "no-such-controller"} {
			var held []string
			var head []wire.Header
			for _, r := range s.Resources() {
				if tr.Owner(r.Path) != c {
					continue
				}
				held = append(held, r.Path)
				if head == nil && isJSON(r.Headers) {
					head = generate.General(generate.Headers(r.Headers))
				}
			}
			if known := c != "no-such-controller"; known != (head != nil) || known != (held != nil) {
				t.Fatalf("%s answers for %d resources, with head %v", c, len(held), head)
			}
			src := tr.Source(c)
			if !reflect.DeepEqual(src.Head(), head) || !slices.Equal(tr.Held(c), held) {
				t.Errorf("%s has head %v and holds %q; want %v and %q", c, src.Head(), tr.Held(c), head, held)
			}
			if head != nil {
				src.Head()[0].Value, tr.Held(c)[0] = "edited", "edited"
				if tr.Source(c).Head()[0].Value == "edited" || tr.Held(c)[0] == "edited" {
					t.Errorf("%s: an edit of one caller's head or paths reaches the next", c)
				}
			}
		}
		if s.reads != 1 {
			t.Errorf("the capture's resources were read whole %d times, want once", s.reads)
		}
	})
}

func TestSlashPair(t *testing.T) {
	machines.Each(t, []string{"sensors"}, func(t *testing.T, m *machines.M) {
		// The capture answered one form of a path and failed the other: each form answers as it was captured.
		p := path.Dir(m.Path("Sensor", 0))
		s := withFailures(t, m, failing(p+"/", ""))
		res, ok := s.Resource(p)
		if !ok {
			t.Fatalf("the capture holds no %s", p)
		}
		tr := New(s)
		src := tr.Source(answerer.BMC)
		if got, ok := src.Captured(p); !ok || got.Status != 200 || string(got.Body) != string(res.Body) {
			t.Errorf("GET %s = %d (%v), want the captured resource", p, got.Status, ok)
		}
		if got, ok := src.Captured(p + "/"); !ok || got.Status != 404 {
			t.Errorf("GET %s/ = %d (%v), want the captured failure", p, got.Status, ok)
		}
		// With one form captured, the other answers as it.
		if _, aliased := s.Alias(p + "/"); aliased {
			t.Fatalf("%s/ was captured too", p)
		}
		only := New(withFailures(t, m))
		if got, ok := only.Source(answerer.BMC).Captured(p + "/"); !ok || got.Status != 200 {
			t.Errorf("GET %s/ with only %s captured = %d (%v), want the resource", p, p, got.Status, ok)
		}
	})
}

func TestQuerySeam(t *testing.T) {
	machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
		s := storeOf(t, m, fixtures.CaptureDirPasses)
		tr := New(s)
		n := 0
		for _, p := range s.Probes() {
			if p.ID != "select-id" || p.Answer == nil {
				continue
			}
			n++
			c := tr.Owner(p.Target)
			got, ok := tr.Source(c).Query(p.Target, "$select=Id")
			if !ok || string(got.Body) != string(p.Answer.Body) {
				t.Errorf("%s's query %s = %q (%v), want the captured answer", c, p.Target, got.Body, ok)
			}
			other := answerer.BMC
			if c == answerer.BMC {
				other = relayIDOf(t, m)
			}
			if _, ok := tr.Source(other).Query(p.Target, "$select=Id"); ok {
				t.Errorf("%s answers a query on %s, which is %s's", other, p.Target, c)
			}
			if _, ok := tr.Source(c).Query(p.Target, "$select=Name"); ok {
				t.Errorf("a query nothing captured is answered on %s", p.Target)
			}
		}
		if n == 0 {
			t.Fatal("the capture holds no select-id probe")
		}
	})
}

// spelled is a capture under another identity: every body it holds, whatever it answers, names the unit anew.
type spelled struct{ Store }

func (s spelled) one(r importer.Resource) importer.Resource {
	r.Body = bytes.ReplaceAll(r.Body, []byte("unit-captured"), []byte("unit-another"))
	return r
}

func (s spelled) Lent() iter.Seq[importer.Resource] {
	return func(yield func(importer.Resource) bool) {
		for r := range s.Store.Lent() {
			if !yield(s.one(r)) {
				return
			}
		}
	}
}

func (s spelled) Resource(path string) (importer.Resource, bool) {
	r, ok := s.Store.Resource(path)
	return s.one(r), ok
}

func (s spelled) Failures() []importer.Resource {
	out := s.Store.Failures()
	for i := range out {
		out[i] = s.one(out[i])
	}
	return out
}

func (s spelled) Failure(path string) (importer.Resource, bool) {
	r, ok := s.Store.Failure(path)
	return s.one(r), ok
}

func TestUnder(t *testing.T) {
	m := machines.Named(t, "relay")
	const gone = "/redfish/v1/Chassis/Gone"
	captured := New(withFailures(t, m, failing(gone, "<p>unit-captured</p>", "Content-Type", "text/html")))
	view := spelled{captured.Store()}
	tr := captured.Under(view)
	if !reflect.DeepEqual(tr, New(view)) {
		t.Error("a capture's tree under another identity is not the tree of the capture under it")
	}
	for tree, want := range map[*Tree]string{tr: "unit-another", captured: "unit-captured"} {
		src := tree.Source(tree.Owner(gone))
		failed, _ := src.Captured(gone)
		page, ok := src.Example(profile.Page)
		if !ok || !strings.Contains(string(failed.Body), want) || !strings.Contains(string(page.Body), want) {
			t.Errorf("the failure %q and the page %q, want both to name %s", failed.Body, page.Body, want)
		}
	}
}
