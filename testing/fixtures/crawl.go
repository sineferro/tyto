// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"bytes"
	"cmp"
	"errors"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/marker/unmark"
	"github.com/sineferro/tyto/internal/redfish"
)

// fetched are the keys the capture tool's crawl requests, in its order: the root, the seeds, and what the bodies
// served link to by a link the crawl follows.
func (b *builder) fetched() []string {
	have := map[string]record{}
	for _, r := range b.resources {
		have[r.path] = r
	}
	queue := []string{serviceRoot}
	queued := map[string]bool{serviceRoot: true}
	add := func(key string) {
		if !queued[key] {
			queued[key] = true
			queue = append(queue, key)
		}
	}
	for _, seed := range redfish.Seeds {
		if _, rule := redfish.Skip(redfish.Link{Raw: seed}, sessionsPath); rule != "session" {
			add(redfish.ParseRef(seed).Key)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, l := range have[queue[i]].links {
			if action, _ := redfish.Skip(l, sessionsPath); action == "" {
				add(redfish.ParseRef(l.Raw).Key)
			}
		}
	}
	return queue
}

// crawlRecords are the answers the capture tool gets from the BMC, in its order: the service root, then each resource its
// crawl fetches and the failure or 404 each link it follows to nothing gets. The tool reads the root as /redfish/v1/ in
// its session phase, and an import keys it by that form; the record is the unslashed form, which the resolved machines
// key it by, and Crawl writes it as the crawl's first line.
func (b *builder) crawlRecords() []answerer.Record {
	have := map[string]record{}
	for _, r := range b.resources {
		have[r.path] = r
	}
	failed := map[string]record{}
	for _, r := range b.failures {
		failed[r.path] = r
	}
	var out []answerer.Record
	for _, key := range b.fetched() {
		r, ok := have[key]
		if !ok {
			r, ok = failed[key]
		}
		if !ok {
			r = b.absent(key)
		}
		rec := answerer.Record{Path: r.path, Status: r.status, Body: r.body}
		for _, h := range r.headers {
			rec.Headers = append(rec.Headers, answerer.Header{Name: h[0], Value: h[1]})
		}
		out = append(out, rec)
	}
	return out
}

// absent is the answer to a request for a resource the BMC does not have.
func (b *builder) absent(path string) record {
	if b.tree != nil {
		if r, ok := b.tree.Missing(path, b.now); ok {
			return recordOf(path, r)
		}
	}
	return b.failing(path, http.StatusNotFound, "", nil)
}

// Crawl writes recs as the capture directory of a crawl that fetched them in order, as the sanitizer leaves one:
// the marker is made with the directory and taken off as the sanitizer takes it off. out must not exist yet.
func Crawl(out string, recs []answerer.Record, at time.Time, family, platform string) error {
	if err := os.Mkdir(out, 0o700); err != nil {
		return err
	}
	c := newCapture()
	c.Tool, c.Start, c.End, c.Role, c.Logout, c.Stop = marker.Fixtures.Name(), at.UTC(), at.UTC(), "bmc", "none",
		capdir.StopComplete
	c.Family, c.PlatformID, c.Pass2 = family, platform, "default"
	w, err := capdir.Create(out, marker.Fixtures, c)
	if err != nil {
		return err
	}
	for i, r := range recs {
		seq := i + 1
		resp, escaped := make([][2]string, len(r.Headers)), []int(nil)
		for j, h := range r.Headers {
			v, raw := capdir.EscapeValue(h.Value)
			if raw {
				escaped = append(escaped, j)
			}
			resp[j] = [2]string{h.Name, v}
		}
		body, err := w.Body(seq, resp, bytes.NewReader(r.Body))
		if err != nil {
			return err
		}
		err = w.Add(capdir.Request{Seq: seq, Phase: capdir.PhaseCrawl, Method: "GET", URL: r.Path, ReqHeaders: [][2]string{},
			Status: r.Status, Reason: cmp.Or(http.StatusText(r.Status), "Unknown"), RespHeaders: resp, RawHeaders: escaped,
			Body: body, Timing: capdir.Timing{TTFB: 10 + seq%90, Total: 20 + seq%90}})
		if err != nil {
			return err
		}
	}
	if err := w.Close(c); err != nil {
		return err
	}
	return unmark.Remove(out)
}

// ReadCrawl is the records of the crawl a capture directory holds, in its order: each line of the crawl phase that
// was answered, its headers as they came.
func ReadCrawl(dir string) ([]answerer.Record, error) {
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var out []answerer.Record
	for _, r := range d.Requests {
		if r.Phase != capdir.PhaseCrawl || r.Status == 0 {
			continue
		}
		rec := answerer.Record{Path: r.URL, Status: r.Status}
		for i, h := range r.RespHeaders {
			v := h[1]
			if slices.Contains(r.RawHeaders, i) {
				var ok bool
				if v, ok = capdir.UnescapeValue(v); !ok {
					return nil, errors.New("fixtures: a header that reads as escaped does not")
				}
			}
			rec.Headers = append(rec.Headers, answerer.Header{Name: h[0], Value: v})
		}
		if r.Body != nil {
			if rec.Body, err = d.Body(r); err != nil {
				return nil, err
			}
		}
		out = append(out, rec)
	}
	return out, nil
}
