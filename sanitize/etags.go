// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"maps"
	"strings"

	"github.com/sineferro/tyto/internal/exit"
)

// maxETagRounds bounds the rounds that find the tags --drop-etags drops: a body that holds a tag dropped changes, so
// its own ETag goes too, and a chain of more than three such bodies after the first drops every tag the input holds.
const maxETagRounds = 4

func addTags(into map[string]bool, v string) {
	for _, t := range entityTags(v) {
		into[t] = true
	}
}

// everyTag is every tag the input's ETag headers and @odata.etag members hold.
func (j *job) everyTag() (map[string]bool, error) {
	all := map[string]bool{}
	for i, r := range j.d.Requests {
		if j.c.dropped[i] {
			continue
		}
		for _, h := range r.RespHeaders {
			if strings.EqualFold(h[0], "ETag") {
				addTags(all, h[1])
			}
		}
		if r.Body == nil {
			continue
		}
		data, err := j.d.Body(r)
		if err != nil {
			return nil, refusal(exit.Internal, "the input could not be read again")
		}
		ob := j.c.budget.open(i, r.RespHeaders, data)
		if ob.opaque {
			continue
		}
		_, values, _ := withoutETags(ob.plain, func(string) bool { return true })
		for _, v := range values {
			addTags(all, v)
		}
	}
	return all, nil
}

// droppedTags are the tags --drop-etags drops, each strong one drawn for so it is swept from the whole output. Each
// round reads every body as the output will hold it under the tags found so far, until a round finds no more.
func (j *job) droppedTags() (*etagDrop, error) {
	tags, changed := map[string]bool{}, map[int]bool{}
	for round := 0; ; round++ {
		e := &etagDrop{on: true, changed: changed, tags: tags}
		next := maps.Clone(tags)
		dry := &written{types: map[string]int{}, tagged: map[string]bool{}}
		for i, r := range j.d.Requests {
			if j.c.dropped[i] {
				continue
			}
			drops := false
			if r.Body != nil {
				data, err := j.d.Body(r)
				if err != nil {
					return nil, refusal(exit.Internal, "the input could not be read again")
				}
				nb, ob, err := j.plan.sweptBody(dry, j.c, i, r, data)
				if err != nil {
					return nil, refusal(exit.Internal, "the input could not be read again")
				}
				if round == 0 {
					changed[i] = !bytes.Equal(nb, ob.plain)
				}
				var values []string
				_, drops, values = e.body(i, ob.opaque, ob.plain, nb)
				for _, v := range values {
					addTags(next, v)
				}
			}
			for _, h := range r.RespHeaders {
				if strings.EqualFold(h[0], "ETag") && (drops || e.has(h[1])) {
					addTags(next, h[1])
				}
			}
		}
		if len(next) == len(tags) {
			return e, nil
		}
		if round == maxETagRounds {
			var err error
			if next, err = j.everyTag(); err != nil {
				return nil, err
			}
		}
		tags = next
		for t := range tags {
			j.c.secret(t)
		}
		if err := j.c.addSecrets(); err != nil {
			return nil, exit.Usagef("the input holds too many identifiers")
		}
		if err := j.draw(); err != nil {
			return nil, err
		}
		if round == maxETagRounds {
			return &etagDrop{on: true, changed: changed, tags: tags}, nil
		}
	}
}
