// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	"slices"
	"strings"

	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
)

// tagKey is the key the controller draws a seeded tag under in the life it is in.
func (s *Sim) tagKey() []byte {
	n := s.lives.Load()
	if n == 0 {
		return s.tagSeed
	}
	h := hmac.New(sha256.New, s.tagSeed)
	h.Write(binary.BigEndian.AppendUint64([]byte("life"), n))
	return h.Sum(nil)
}

// inBody reports whether the family says that a body at path repeats the tag its head gives, and in the head's form.
func (s *Sim) inBody(path string) bool {
	return s.binding != nil && s.binding.ETag != nil && s.binding.ETag(path).InBody != 0
}

// tagged is res with body in place of was, the body it was captured with, tagged by the rule of path's controller
// where they differ, as of view.
func (s *Sim) tagged(path string, res Resource, was, body []byte, view View) Resource {
	if bytes.Equal(body, was) {
		return res
	}
	res.Body = body
	if s.binding == nil || s.binding.ETag == nil {
		return res
	}
	tag := ""
	at := -1
	for i, h := range res.Header {
		if strings.EqualFold(h.Name, "ETag") {
			tag, at = h.Value, i
			break
		}
	}
	key := s.tagKey()
	if m := s.remembered(view); m != nil {
		key = m.tagKey
	}
	rule := s.binding.ETag(path)
	fresh := rule.Tag(key, path, tag, was, body)
	res.Header = slices.Clone(res.Header)
	switch {
	case at < 0 && rule.InBody != 0:
		res.Body = withoutMember(body, tagName)
	case at < 0:
	case fresh == "":
		res.Header = slices.Delete(res.Header, at, at+1)
		if rule.InBody != 0 {
			res.Body = withoutMember(body, tagName)
		}
	case rule.InBody != 0:
		res.Header[at] = wire.Header{Name: res.Header[at].Name, Value: fresh}
		res.Body = repeated(body, fresh)
	default:
		res.Header[at] = wire.Header{Name: res.Header[at].Name, Value: fresh}
		res.Body = retagged(body, tag, fresh)
	}
	return res
}

// tagName is the member in which a body repeats its tag.
const tagName = "@odata.etag"

// repeated is body with the tag it repeats at its top level, in whatever form, fresh.
func repeated(body []byte, fresh string) []byte {
	ms, err := redfish.Members(body)
	i := rfbody.Index(ms, tagName)
	if err != nil || i < 0 {
		return body
	}
	quoted, err := jsontext.AppendQuote(nil, fresh)
	if err != nil {
		return body
	}
	return slices.Concat(body[:ms[i].Value.Start], quoted, body[ms[i].Value.End:])
}

// retagged is body with the tag it repeats at its top level fresh, where it repeats the one it was captured with.
func retagged(body []byte, captured, fresh string) []byte {
	tag, ok := topLevel(body, tagName)
	if !ok {
		return body
	}
	if was, err := jsontext.AppendUnquote(nil, tag); err != nil || string(was) != captured {
		return body
	}
	return repeated(body, fresh)
}

// accountsTag is the tag of body, the account listing served in place of was, captured with the tag captured: by the
// family's rule where the controller has one, else a digest of its own.
func (s *Sim) accountsTag(captured string, was, body []byte) string {
	if s.binding != nil && s.binding.ETag != nil {
		if tag := s.binding.ETag(s.accts).Tag(s.tagKey(), s.accts, captured, was, body); tag != "" {
			return tag
		}
	}
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// bodyTag is the @odata.etag body holds at its top, as written, and whether it holds one.
func bodyTag(body []byte) ([]byte, bool) {
	pairs, err := membersOf(body)
	if err != nil {
		return nil, false
	}
	for _, p := range pairs {
		if p.key == tagName {
			return p.raw, true
		}
	}
	return nil, false
}

// current says whether tags, an If-Match's list, names the tag of the resource at path as a read of it as of snap
// would be given it. A resource served with no tag is never stale. Weak and strong forms of one tag match.
func (s *Sim) current(path, tags string, snap machine.Instant) bool {
	res, ok := s.src.Captured(path)
	if !ok {
		return true
	}
	res, _, _, _ = s.asServed(path, res, Live(snap))
	tag, _ := header(res.Header, "ETag")
	if tag == "" {
		return true
	}
	for t := range strings.SplitSeq(tags, ",") {
		if t = strings.TrimSpace(t); t == "*" || strings.TrimPrefix(t, "W/") == strings.TrimPrefix(tag, "W/") {
			return true
		}
	}
	return false
}
