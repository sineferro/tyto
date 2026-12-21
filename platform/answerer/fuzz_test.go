// SPDX-License-Identifier: BSD-3-Clause

package answerer_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/answerer"
)

var (
	hex24 = regexp.MustCompile(`^"[0-9A-Fa-f]{24}"$`)
	hex10 = regexp.MustCompile(`^"[0-9A-Fa-f]{10}"$`)
)

// reference is the crafted rule stated whole: one ETag and one Content-Type at most; the ETag 24 hex digits
// (BMC), 10 (relayed controller) or absent (BMC beside a charset, else no vote), any other form unmatched; on a JSON type
// a charset parameter with a value votes BMC and its absence the relayed controller; a Pragma votes the relayed controller
// and its absence BMC; only votes that agree name a controller.
func reference(headers []answerer.Header) answerer.ID {
	var etags, types []string
	pragma := false
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "etag":
			etags = append(etags, h.Value)
		case "content-type":
			types = append(types, h.Value)
		case "pragma":
			pragma = true
		}
	}
	if len(etags) > 1 || len(types) != 1 {
		return answerer.Unknown
	}
	var votes []answerer.ID
	params := strings.Split(types[0], ";")
	media := strings.ToLower(strings.TrimSpace(params[0]))
	charset := answerer.Unknown
	if media == "application/json" || strings.HasSuffix(media, "+json") {
		charset = relayed
		for _, p := range params[1:] {
			name, value, _ := strings.Cut(p, "=")
			if strings.EqualFold(strings.TrimSpace(name), "charset") && strings.TrimSpace(value) != "" {
				charset = answerer.BMC
			}
		}
	}
	switch {
	case len(etags) == 0:
		if charset == answerer.BMC {
			votes = append(votes, answerer.BMC)
		}
	case hex24.MatchString(etags[0]):
		votes = append(votes, answerer.BMC)
	case hex10.MatchString(etags[0]):
		votes = append(votes, relayed)
	default:
		return answerer.Unknown
	}
	if charset != answerer.Unknown {
		votes = append(votes, charset)
	}
	if pragma {
		votes = append(votes, relayed)
	} else {
		votes = append(votes, answerer.BMC)
	}
	for _, v := range votes[1:] {
		if v != votes[0] {
			return answerer.Unknown
		}
	}
	return votes[0]
}

// FuzzAnswering holds the rule to the reference for every fingerprint, under any header-name case and beside headers
// the rule does not read.
func FuzzAnswering(f *testing.F) {
	for _, s := range []struct {
		etag, etag2, contentType string
		pragma                   bool
	}{
		{nativeTag, "", charset, false}, {relayedTag, "", bare, true}, {"", "", charset, false},
		{nativeTag, "", charset, true}, {relayedTag, "", charset, true}, {`W/"7C41E09B2D"`, "", bare, true},
		{"\x00", "", "application/json;charset=utf-8", false}, {nativeTag + ", " + nativeTag, "", charset, false},
		{relayedTag, relayedTag, bare, true}, {nativeTag, "", " APPLICATION/JSON ; CHARSET=x", false},
		{`"0123456789"`, "", "application/xml", false},
	} {
		f.Add(s.etag, s.etag2, s.contentType, s.pragma)
	}
	f.Fuzz(func(t *testing.T, etag, etag2, contentType string, pragma bool) {
		if got := answerer.Answering(fingerprint, nativeMarks()); got != answerer.BMC {
			t.Fatalf("the native marks answered %q", got)
		}
		var h []answerer.Header
		for _, e := range []string{etag, etag2} {
			if e != "" {
				h = append(h, answerer.Header{Name: "ETag", Value: e})
			}
		}
		h = append(h, answerer.Header{Name: "Content-Type", Value: contentType})
		if pragma {
			h = append(h, answerer.Header{Name: "Pragma", Value: "no-cache"})
		}
		got := answerer.Answering(fingerprint, h)
		if want := reference(h); got != want {
			t.Fatalf("answered %q, want %q", got, want)
		}
		if again := answerer.Answering(fingerprint, lowered(h)); again != got {
			t.Fatalf("lower-cased names answered %q, as given %q", again, got)
		}
		extra := append([]answerer.Header{{Name: "X-Frame-Options", Value: etag}}, h...)
		if again := answerer.Answering(fingerprint, extra); again != got {
			t.Fatalf("an unread header moved the answer from %q to %q", got, again)
		}
	})
}
