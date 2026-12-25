// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
)

// CapturedHead is a captured answer's header list as Head lists it: each as name and value, Date left out.
func CapturedHead(hs []importer.Header) []string {
	out := make([]wire.Header, len(hs))
	for i, h := range hs {
		out[i] = wire.Header{Name: h.Name, Value: h.Value}
	}
	return Head(out)
}

// AsCaptured fails unless the answer is the captured one: status, head as captured but for the Date, and bytes.
// It reports what differs by status, length and digest alone, since a capture may be a real one.
func AsCaptured(t *testing.T, what string, got *wire.Response, want importer.Resource) {
	t.Helper()
	Differs(t, what, got.Status, Head(got.Headers), got.Body, want.Status, CapturedHead(want.Headers), want.Body)
}

// Differs fails when an answer is not the one wanted, naming each part by its length and digest.
func Differs(t *testing.T, what string, status int, h []string, body []byte, wantStatus int, wantH []string,
	wantBody []byte) {
	t.Helper()
	if msg := Mismatch(what, status, h, body, wantStatus, wantH, wantBody); msg != "" {
		t.Error(msg)
	}
}

// Mismatch is what differs reports, or empty when the answer is the one wanted.
func Mismatch(what string, status int, h []string, body []byte, wantStatus int, wantH []string, wantBody []byte) string {
	if status == wantStatus && slices.Equal(h, wantH) && bytes.Equal(body, wantBody) {
		return ""
	}
	return fmt.Sprintf("%s = %d, head %s, body %s; want %d, head %s, body %s", what, status,
		Digest([]byte(strings.Join(h, "\n"))), Digest(body), wantStatus, Digest([]byte(strings.Join(wantH, "\n"))),
		Digest(wantBody))
}

// Digest names bytes by their length and the start of their SHA-256.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%d bytes %x", len(b), sum[:6])
}

// ErrorObject is a Redfish error body's code and its first extended message id.
func ErrorObject(t *testing.T, body []byte) (code, id string) {
	t.Helper()
	var v struct {
		Error struct {
			Code string `json:"code"`
			Info []struct {
				MessageID string `json:"MessageId"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &v); err != nil || len(v.Error.Info) == 0 {
		t.Fatalf("body %q is no error object with an extended message: %v", body, err)
	}
	return v.Error.Code, v.Error.Info[0].MessageID
}

// ProbeAnswers are the store's sent probes by id.
func ProbeAnswers(t *testing.T, s *importer.Store) map[capdir.ProbeID]importer.Probe {
	t.Helper()
	out := map[capdir.ProbeID]importer.Probe{}
	for _, p := range s.Probes() {
		if p.Answer != nil {
			out[p.ID] = p
		}
	}
	if len(out) == 0 {
		t.Fatal("the capture holds no answered probe")
	}
	return out
}

// errorIDs are a Redfish error body's code, its first extended message id and that entry's MessageArgs, and whether
// the body is one.
func errorIDs(body []byte) (code, id string, args []json.RawMessage, ok bool) {
	var v struct {
		Error struct {
			Code string `json:"code"`
			Info []struct {
				MessageID string            `json:"MessageId"`
				Args      []json.RawMessage `json:"MessageArgs"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Error.Info) == 0 {
		return "", "", nil, false
	}
	return v.Error.Code, v.Error.Info[0].MessageID, v.Error.Info[0].Args, true
}

// RefusedAs fails unless the answer is the refusal want, in the form of a controller with errs, naming nothing of
// the request in MessageArgs, and carries nothing of PlantedMark.
func RefusedAs(t *testing.T, what string, got *wire.Response, errs profile.Errors, want profile.Refusal) {
	t.Helper()
	if want.Status == 0 {
		t.Errorf("%s: the profile states no refusal to compare with", what)
		return
	}
	unquoted(t, what, got)
	if got.Status != want.Status {
		t.Errorf("%s = %d %.200q, want the refusal's %d", what, got.Status, got.Body, want.Status)
		return
	}
	switch want.Form {
	case profile.Redfish:
		_, id, args, ok := errorIDs(got.Body)
		if !ok || id != errs.MessageID.V+want.Message {
			t.Errorf("%s: message %q, want %q", what, id, errs.MessageID.V+want.Message)
		}
		if len(args) != 0 {
			t.Errorf("%s: the refusal carries MessageArgs %q", what, args)
		}
	case profile.Empty:
		if len(got.Body) != 0 {
			t.Errorf("%s: body %q, want none", what, got.Body)
		}
	}
	if want.Location != "" {
		if loc, n := Value(got.Headers, "Location"); n != 1 || loc != want.Location {
			t.Errorf("%s: Location %q (%d of them), want %q", what, loc, n, want.Location)
		}
	}
}

// unquoted fails if the answer carries plantedMark anywhere, head or body, in any case.
func unquoted(t *testing.T, what string, got *wire.Response) {
	t.Helper()
	lower := strings.ToLower(PlantedMark)
	for _, h := range got.Headers {
		if strings.Contains(strings.ToLower(h.Name+h.Value), lower) {
			t.Errorf("%s: header %q quotes the query", what, h.Name)
		}
	}
	if bytes.Contains(bytes.ToLower(got.Body), []byte(lower)) {
		t.Errorf("%s: the body quotes the query", what)
	}
}

// AnsweredBy fails unless the answer bears the head of c.
func AnsweredBy(t *testing.T, marks profile.Fingerprint, what string, got *wire.Response, c answerer.ID) {
	t.Helper()
	if a := answerer.Answering(marks, FromWire(got.Headers)); a != c {
		t.Errorf("%s has the head of %q, want %q's", what, a, c)
	}
}

// Derived fails unless the answer, a body the capture holds no answer for, carries no ETag.
func Derived(t *testing.T, what string, got *wire.Response) {
	t.Helper()
	if etag, n := Value(got.Headers, "ETag"); n != 0 {
		t.Errorf("%s is a derived body with the ETag %q", what, etag)
	}
}

// ResourceAt is the captured 2xx body at p.
func ResourceAt(t *testing.T, s *importer.Store, p string) importer.Resource {
	t.Helper()
	res, ok := s.Resource(p)
	if !ok {
		t.Fatalf("the capture holds no resource at %s", p)
	}
	return res
}

// WantExpanded is body as the expand e gives it from the capture s: each reference e selects is replaced by the captured
// object it names, as rfbody.InlineAt splices them. A relayed resource is expanded no more than relayCap levels below.
func WantExpanded(t testing.TB, s *importer.Store, body []byte, e rfbody.Expand, relayCap int) []byte {
	t.Helper()
	parts, err := rfbody.InlineAt(body, e, func(p string, _ int) ([]byte, int, bool) {
		if k, aliased := s.Alias(p); aliased {
			p = k
		}
		res, ok := s.Resource(p)
		switch {
		case !ok || !bytes.HasPrefix(res.Body, []byte("{")):
			return nil, 0, false
		case res.Controller != answerer.BMC && res.Controller != answerer.Unknown:
			return res.Body, relayCap, true
		}
		return res.Body, e.Levels, true
	}, rfbody.Bounds{Bodies: 1 << 20, Bytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	return slices.Concat(parts...)
}

// WantInlined is body as a $expand=.($levels=levels) gives it from s, with no cap on a relayed resource.
func WantInlined(t testing.TB, s *importer.Store, body []byte, levels int) []byte {
	t.Helper()
	return WantExpanded(t, s, body, rfbody.Expand{Kind: '.', Levels: levels}, 1<<10)
}

// RecordAt is the index of the record at p.
func RecordAt(t *testing.T, recs []answerer.Record, p string) int {
	t.Helper()
	i := slices.IndexFunc(recs, func(r answerer.Record) bool { return r.Path == p })
	if i < 0 {
		t.Fatalf("the dump holds no record at %s", p)
	}
	return i
}

// CapturedTag is a captured head's ETag.
func CapturedTag(hs []importer.Header) string {
	for _, h := range hs {
		if strings.EqualFold(h.Name, "ETag") {
			return h.Value
		}
	}
	return ""
}

// RefusalKind is the kind err refuses with: none for no error, and "other" for an error that is no refusal.
func RefusalKind(err error) admission.Kind {
	if err == nil {
		return admission.Kind{}
	}
	if k, ok := admission.KindOf(err); ok {
		return k
	}
	return admission.NewKind("other", "", exit.Internal)
}

// ReadsWith fails unless a GET of the systems collection in the session of token answers 200; what names the case.
func ReadsWith(t *testing.T, n Served, what, token string) {
	t.Helper()
	if r := RedfishDo(t, n, "GET", SystemsAt, "", "X-Auth-Token", token); r.Status != 200 {
		t.Errorf("%s: GET with the token = %d %q, want 200", what, r.Status, r.Body)
	}
}

// IsUnauthorized reports whether r is NodeRules' unauthorised form.
func IsUnauthorized(r Reply) bool {
	want := NodeRules.Unauthorized
	return r.Status == want.Status && r.Body == string(want.Body) &&
		slices.Equal(r.Header.Values("OData-Version"), []string{"4.0", "4.0"}) &&
		r.Header.Get("WWW-Authenticate") == `Sigil realm="node-realm"`
}

// RefusedWith fails unless a GET of the systems collection in the session of token is refused in NodeRules'
// unauthorised form; what names the case.
func RefusedWith(t *testing.T, n Served, what, token string) {
	t.Helper()
	if r := RedfishDo(t, n, "GET", SystemsAt, "", "X-Auth-Token", token); !IsUnauthorized(r) {
		t.Errorf("%s: GET with the token = %d %v %q, want the unauthorised form", what, r.Status, r.Header, r.Body)
	}
}

// Unswitched rewrites the set file at path to switch no capability on, its other keys as they were.
func Unswitched(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	testkit.Must(t, err)
	head, rest, _ := strings.Cut(string(body), "capabilities:\n")
	_, stated, _ := strings.Cut(rest, "stated:\n")
	WriteAt(t, filepath.Dir(path), filepath.Base(path), head+"stated:\n"+stated)
}
