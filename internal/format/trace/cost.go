// SPDX-License-Identifier: BSD-3-Clause

package trace

// What a line holds decoded beyond its texts: the line itself, each list entry, each body and each part.
const (
	lineCost  = 544
	entryCost = 48
	bodyCost  = 256
	partCost  = 96
	// recordCost is a record other than a line, beyond its role or cut seqs.
	recordCost = 64
)

// cost is about the bytes r takes decoded, held by a reader.
func (r Record) cost() int64 {
	switch {
	case r.Line != nil:
		return r.Line.cost()
	case r.Stop != nil:
		return recordCost + 8*int64(len(r.Stop.Cut))
	}
	return recordCost + int64(len(r.Role))
}

func (l *Line) cost() int64 {
	n := lineCost
	text := func(ts ...string) {
		for _, t := range ts {
			n += textCost(len(t))
		}
	}
	text(l.Label, string(l.Method), string(l.Path), string(l.RawPath), string(l.RawQuery), l.Auth,
		string(l.ReqHeaders.ContentType), string(l.RespHeaders.Location), string(l.RespHeaders.RetryAfter),
		l.Status.Failure, l.Origin)
	fields := func(fs []Field) {
		for _, f := range fs {
			n += entryCost
			text(string(f.Name), string(f.Value))
		}
	}
	fields(l.ReqHeaderList)
	fields(l.RespHeaderList)
	fields(l.Trailers)
	for _, i := range l.Interim {
		n += entryCost
		fields(i.Headers)
	}
	for _, p := range l.Query {
		n += entryCost
		text(string(p.Name))
		if p.Value != nil {
			n += entryCost
			text(string(*p.Value))
		}
	}
	for _, b := range []*Body{l.ReqBody, l.RespBody} {
		if b == nil {
			continue
		}
		n += bodyCost
		text(b.File, b.SHA256, string(b.Type), b.Reason)
		for _, p := range b.Parts {
			n += partCost
			text(p.SHA256, p.File, p.Reason)
			fields(p.Headers)
		}
	}
	return int64(n)
}

// textCost is what a text of n bytes takes held, with room for the allocator's rounding: a short one's size class
// wastes an eighth at most, a long one's pages a page.
func textCost(n int) int {
	if n > 32<<10 {
		return n + n/16 + 8<<10
	}
	return n + n/8
}
