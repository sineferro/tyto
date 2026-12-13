// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
)

// volatileKinds are the types, besides log entry collections, whose resources the default second pass sends again.
var volatileKinds = []string{"Sensor", "Thermal", "Power", "EnvironmentMetrics", "MetricReport", "Manager", "PortMetrics",
	"ThermalSubsystem", "ThermalMetrics", "Fan", "LeakDetector", "PowerSubsystem", "PowerSupply", "PowerSupplyMetrics"}

// answer is what the second pass keeps of a candidate's last first-pass answer: its line, its body's
// record, and the header fields it compares. A field is kept as a digest, so what the run holds per
// resource does not grow with what the BMC sent.
type answer struct {
	seq          int
	body         capdir.Body
	etag, length field
}

// field is a digest of the first field of a name in a head, and whether the head had one.
type field struct {
	sum     [sha256.Size]byte
	present bool
}

// answered is what the pass keeps of rep, nil unless it is a whole 200 whose JSON body was written.
func answered(rep reply) *answer {
	resp := rep.resp
	if rep.err != nil || resp == nil || resp.Status != http.StatusOK || !gives(resp) || rep.file == nil {
		return nil
	}
	return &answer{seq: rep.seq, body: *rep.file, etag: fieldOf(resp, "ETag"), length: fieldOf(resp, "Content-Length")}
}

func fieldOf(resp *wire.Response, name string) field {
	v, ok := wire.Get(resp.Headers, name)
	return field{sha256.Sum256([]byte(v)), ok}
}

// keep takes rep as its last first-pass answer.
func (s *state) keep(it *item, rep reply) {
	a := answered(rep)
	if a == nil {
		delete(s.firsts, it)
		return
	}
	if s.firsts == nil {
		s.firsts = map[*item]*answer{}
	}
	s.firsts[it] = a
	firstHook(it.url, *a)
}

// pass2 sends the selected resources again, once the delay and a read of the run's own session have
// passed, and compares each answer with the first. It returns the stop that ended it.
func (s *state) pass2(ctx context.Context, p *prior) *stop {
	if s.r.Pass2 == Pass2None {
		return nil
	}
	s.vol = &capdir.Volatile{Resources: []capdir.Refetch{}}
	selected, st := s.selection(ctx)
	if st != nil {
		return st
	}
	if len(selected) > 0 {
		k, held, heldBytes := 0, 0, int64(0)
		for ; k < len(selected) && p.pass2[selected[k].url] != nil; k++ {
			it := selected[k]
			first, st := s.walkFirst(it)
			if st != nil {
				return st
			}
			second, err := s.replyOf(p.pass2[it.url])
			if err != nil {
				s.writeFailed()
				return s.writeErr
			}
			e := s.compare(it, first, second)
			held += len(e.Changes)
			for _, c := range e.Changes {
				heldBytes += int64(len(c.Pointer))
			}
			s.vol.Resources = append(s.vol.Resources, e)
		}
		if k == 0 {
			s.notBefore = s.lastEnd.Add(s.r.Limits.Pass2Delay)
			if s.session != "" {
				if _, st := s.get(ctx, call{phase: capdir.PhaseSession, target: s.session, alive: true}); st != nil {
					return st
				}
			}
		}
		if st := s.refetch(ctx, selected[k:], held, heldBytes); st != nil {
			return st
		}
	}
	s.vol.Complete = true
	return nil
}

// refetch sends each item again, listing it in volatile.json once its request's line was written. The
// changes it lists count toward the crawl's bounds.
func (s *state) refetch(ctx context.Context, items []*item, held int, heldBytes int64) *stop {
	lim := s.r.Limits
	for _, it := range items {
		first, st := s.walkFirst(it)
		if st != nil {
			return st
		}
		rep, st := s.get(ctx, call{phase: capdir.PhasePass2, target: it.url, keep: true, bare: it == s.root})
		switch {
		case s.writeErr != nil:
			return s.writeErr
		case rep.seq == 0:
			return st
		}
		e := s.compare(it, first, rep)
		held += len(e.Changes)
		for _, c := range e.Changes {
			heldBytes += int64(len(c.Pointer))
		}
		if held > lim.MaxLinks || heldBytes > lim.MaxLinkBytes {
			return cmp.Or(st, stopped(capdir.StopMaxLinks))
		}
		s.vol.Resources = append(s.vol.Resources, e)
		if st != nil {
			return st
		}
	}
	return nil
}

// selection is the crawl's resources in the order it first requested them whose last first-pass answer
// was a whole 200 JSON body that passes the comparison walk, of a key no tainting link named, and, unless
// the mode takes every one, whose type is one whose values move. A signal or the runtime cap ends it.
func (s *state) selection(ctx context.Context) ([]*item, *stop) {
	var out []*item
	for _, it := range s.cr.queue {
		switch {
		case ctx.Err() != nil:
			return nil, stopped(capdir.StopSignal)
		case s.remaining() <= 0:
			return nil, stopped(capdir.StopMaxRuntime)
		case s.firsts[it] == nil || s.cr.named[it.key] && it != s.root: // the root is never held to the taint, as for the probes
			continue
		}
		tree, st := s.walkFirst(it)
		if st != nil {
			return nil, st
		}
		if tree != nil && (s.r.Pass2 == Pass2All || s.cr.moves(it, tree.Type)) {
			out = append(out, it)
		}
	}
	return out, nil
}

// moves says whether the default pass takes it, of type odataType: a log entry collection only as its
// first page, which no nextLink names.
func (c *crawler) moves(it *item, odataType string) bool {
	if strings.HasPrefix(odataType, "#LogEntryCollection.") {
		return !c.paged[it.key] && (it.log == nil || it.log.first == it)
	}
	return slices.ContainsFunc(volatileKinds, func(k string) bool { return strings.HasPrefix(odataType, "#"+k+".") })
}

// compare is it's entry in volatile.json for rep, the last answer to its pass-2 request, against first,
// its first body walked.
func (s *state) compare(it *item, first *redfish.Tree, rep reply) capdir.Refetch {
	e := capdir.Refetch{URL: it.url, First: s.firsts[it].seq, Second: rep.seq}
	if rep.resp != nil {
		e.Status = rep.resp.Status
	}
	switch {
	case rep.resp == nil:
		e.Reason = "none"
	case e.Status != http.StatusOK:
		e.Reason = "status"
	case rep.err != nil:
		e.Reason = "body"
	case !gives(rep.resp):
		e.Reason = "media"
	}
	if e.Reason != "" {
		return e
	}
	second := s.walk(unmarked([]byte(s.scrub.String(string(rep.resp.Body)))))
	if first == nil || second == nil {
		e.Reason = "parse"
		return e
	}
	changes, capped := redfish.Compare(first, second, s.r.Limits.Pass2Changes)
	e.Compared, e.Changes = true, make([]capdir.Change, len(changes))
	for i, c := range changes {
		e.Changes[i] = capdir.Change{Pointer: c.Pointer, Kind: c.Kind}
	}
	e.Capped = new(capped)
	e.ETagChanged = new(s.firsts[it].etag != fieldOf(rep.resp, "ETag"))
	e.LengthChanged = new(s.firsts[it].length != fieldOf(rep.resp, "Content-Length"))
	return e
}

// walkFirst is it's first body, read back from its file and scrubbed as the second is, through the comparison walk:
// nil when it does not pass. A body that cannot be read back stops the run.
func (s *state) walkFirst(it *item) (*redfish.Tree, *stop) {
	body, err := s.w.ReadBody(s.firsts[it].body)
	if err != nil {
		s.writeFailed()
		return nil, s.writeErr
	}
	return s.walk(unmarked(body)), nil
}

// unmarked is body with each redaction as one marker, whatever its length: the first body was scrubbed as written,
// the second as the run knows its secrets now, and a secret's redactions may run to other lengths in each.
func unmarked(body []byte) []byte {
	out := make([]byte, 0, len(body))
	for {
		i := bytes.IndexByte(body, '<')
		if i < 0 {
			return append(out, body...)
		}
		out = append(out, body[:i]...)
		if n := credential.MarkedAt(string(body[i:min(len(body), i+maxMarker)])); n > 0 {
			out, body = append(out, oneMarker...), body[i+n:]
			continue
		}
		out, body = append(out, '<'), body[i+1:]
	}
}

// oneMarker stands for every redaction in a body compared; no longer than the shortest.
const oneMarker = "<redacted>"

// maxMarker is the longest redaction there is.
var maxMarker = len(credential.Redaction(math.MaxInt))

// walk is body through the comparison walk, nil when it does not pass.
func (s *state) walk(body []byte) *redfish.Tree {
	tree, err := redfish.Walk(body, s.r.Limits.MaxLinks, s.r.Limits.MaxLinkBytes)
	if err != nil {
		return nil
	}
	return tree
}
