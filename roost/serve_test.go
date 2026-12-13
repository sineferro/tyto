// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/roost/errobj"
)

// served is the machine of two controllers, a and b, serving the resources, as they answer a read.
func served(ctls map[string]roost.AnswerStyle, res ...roost.Res) (*roost.Expanded, []roost.Served) {
	x := &roost.Expanded{Oracle: &roost.Oracle{Styles: ctls}, Resources: res}
	return x, x.Serve()
}

func headerOf(hs [][2]string, name string) []string {
	var out []string
	for _, h := range hs {
		if strings.EqualFold(h[0], name) {
			out = append(out, h[1])
		}
	}
	return out
}

func TestServe(t *testing.T) {
	head := [][]string{{"Content-Type", "${type}"}, {"Content-Length", "${length}"}, {"ETag", "${etag}"},
		{"Allow", "${allow}"}, {"X-Marked", "yes", "m"}, {"Pragma", "no-cache"}}
	ctls := map[string]roost.AnswerStyle{
		"a": {ETag: &roost.ETag{Digits: 8, Quoted: true}, ContentType: "application/json", Headers: head},
		"w": {ETag: &roost.ETag{Digits: 6, Weak: true, Upper: true, Quoted: true}, ContentType: "text/plain", Headers: head},
		"b": {ETag: &roost.ETag{Digits: 4, InBody: true, Quoted: true}, Headers: head, Encoding: "sorted"},
		"p": {ETag: &roost.ETag{Digits: 8, WithPath: true}, Headers: head},
		"n": {Headers: [][]string{{"Content-Type", "${type}"}, {"Allow", "${allow}"}}, ContentType: "application/json"},
	}
	obj := roost.Object{{Name: "Z", Value: "1"}, {Name: "A", Value: roost.Number("2")}}
	res := []roost.Res{
		{Path: "/x/a", Style: "a", Allow: "GET", Body: obj, HeaderTags: []string{"m"}},
		{Path: "/x/over", Style: "a", Allow: "GET, PATCH", Body: obj, ContentType: "text/html"},
		{Path: "/x/w", Style: "w", Allow: "GET", Body: obj},
		{Path: "/x/b", Style: "b", Allow: "GET", Body: obj},
		{Path: "/x/text", Style: "a", Allow: "GET", Text: "plain words"},
		{Path: "/x/p1", Style: "p", Allow: "GET", Body: obj},
		{Path: "/x/p2", Style: "p", Allow: "GET", Body: obj},
		{Path: "/x/a2", Style: "a", Allow: "GET", Body: obj, HeaderTags: []string{"m"}},
		{Path: "/x/n", Style: "n", Allow: "GET", Body: obj},
		{Path: "/x/built", Style: "n", Allow: "GET", Build: "Thing", Version: "v1_0_0",
			Body: roost.Object{{Name: "Name", Value: "n"}}},
	}
	x, got := served(ctls, res...)
	at := map[string]roost.Served{}
	for _, s := range got {
		at[s.Path] = s
	}
	if len(got) != len(res) || len(at) != len(res) {
		t.Fatalf("Serve gave %d resources, %d distinct, want %d", len(got), len(at), len(res))
	}
	t.Run("a body is written as its controller writes it, the head of its builder first", func(t *testing.T) {
		for path, want := range map[string]string{"/x/a": `{"Z":"1","A":2}`, "/x/text": "plain words",
			"/x/built": `{"@odata.type":"#Thing.v1_0_0.Thing","@odata.id":"/x/built","Id":"built","Name":"n"}`} {
			if got := string(at[path].Body); got != want {
				t.Errorf("%s body = %s, want %s", path, got, want)
			}
		}
		if got := string(at["/x/b"].Body); !strings.HasPrefix(got, `{"@odata.etag":"\"`) ||
			!strings.HasSuffix(got, `\"","A":2,"Z":"1"}`) {
			t.Errorf("a sorted controller's body = %s, want its members sorted", got)
		}
		if at["/x/text"].Obj != nil {
			t.Error("a text has an object")
		}
	})
	t.Run("the headers a controller writes: its type, its ETag in its form, the marked ones for a mark", func(t *testing.T) {
		hex := regexp.MustCompile(`^"[0-9a-f]{8}"$`)
		if etag := headerOf(x.Sent(at["/x/a"]), "ETag"); len(etag) != 1 || !hex.MatchString(etag[0]) {
			t.Errorf("ETag = %q, want 8 lower-case hex digits, quoted", etag)
		}
		weak := regexp.MustCompile(`^W/"[0-9A-F]{6}"$`)
		if etag := headerOf(x.Sent(at["/x/w"]), "ETag"); len(etag) != 1 || !weak.MatchString(etag[0]) {
			t.Errorf("a weak, upper-case ETag = %q", etag)
		}
		for path, want := range map[string]string{"/x/a": "application/json", "/x/over": "text/html", "/x/w": "text/plain"} {
			if got := headerOf(x.Sent(at[path]), "Content-Type"); !slices.Equal(got, []string{want}) {
				t.Errorf("%s Content-Type = %q, want %q", path, got, want)
			}
		}
		if got := headerOf(x.Sent(at["/x/over"]), "Allow"); !slices.Equal(got, []string{"GET, PATCH"}) {
			t.Errorf("Allow = %q", got)
		}
		if got := headerOf(x.Sent(at["/x/a"]), "X-Marked"); !slices.Equal(got, []string{"yes"}) {
			t.Errorf("a marked header on a marked resource = %q", got)
		}
		if got := headerOf(x.Sent(at["/x/w"]), "X-Marked"); got != nil {
			t.Errorf("a marked header on an unmarked resource = %q, want none", got)
		}
		if got := headerOf(x.Sent(at["/x/a"]), "Pragma"); !slices.Equal(got, []string{"no-cache"}) {
			t.Errorf("a fixed header = %q", got)
		}
	})
	t.Run("a controller with no ETag writes none", func(t *testing.T) {
		if got := headerOf(x.Sent(at["/x/n"]), "ETag"); got != nil {
			t.Errorf("ETag = %q, want none", got)
		}
	})
	t.Run("a body that carries its ETag has the one its header gives", func(t *testing.T) {
		header := headerOf(x.Sent(at["/x/b"]), "ETag")
		in := regexp.MustCompile(`"@odata.etag":"(\\"[0-9a-f]{4}\\")"`).FindStringSubmatch(string(at["/x/b"].Body))
		if len(header) != 1 || in == nil || header[0] != strings.ReplaceAll(in[1], `\"`, `"`) {
			t.Errorf("header %q, body %q: want the same quoted digits", header, in)
		}
		if at["/x/a"].ETag != "" || at["/x/b"].ETag == "" {
			t.Errorf("the digits a body carries: a %q, b %q", at["/x/a"].ETag, at["/x/b"].ETag)
		}
	})
	t.Run("a controller that hashes the path too gives two paths of one body two digests, and another, one", func(t *testing.T) {
		etag := func(path string) string { return headerOf(x.Sent(at[path]), "ETag")[0] }
		if etag("/x/p1") == etag("/x/p2") || etag("/x/a") != etag("/x/a2") {
			t.Errorf("digests %s, %s with the path; %s, %s without", etag("/x/p1"), etag("/x/p2"), etag("/x/a"), etag("/x/a2"))
		}
	})
	t.Run("the same path and body give the same digits, and another body other digits", func(t *testing.T) {
		again := x.Sent(at["/x/a"])
		other := at["/x/a"]
		other.Body = []byte(`{"Z":"2"}`)
		if !slices.Equal(headerOf(again, "ETag"), headerOf(x.Sent(at["/x/a"]), "ETag")) ||
			slices.Equal(headerOf(again, "ETag"), headerOf(x.Sent(other), "ETag")) {
			t.Error("the ETag does not follow the body")
		}
	})
}

// Records are the resources as records hold the answers to reading them, in the order served: the path, a 200, the
// headers the controller writes, and the body.
func TestRecords(t *testing.T) {
	head := [][]string{{"Content-Type", "${type}"}, {"Content-Length", "${length}"}, {"ETag", "${etag}"}}
	ctls := map[string]roost.AnswerStyle{
		"a": {ETag: &roost.ETag{Digits: 8, Quoted: true}, ContentType: "application/json", Headers: head},
		"n": {Headers: [][]string{{"Content-Length", "${length}"}}},
	}
	obj := roost.Object{{Name: "Z", Value: "1"}}
	x, got := served(ctls, roost.Res{Path: "/x/a", Style: "a", Body: obj}, roost.Res{Path: "/x/t", Style: "n", Text: "words"})
	recs := x.Records(nil)
	if len(recs) != len(got) || len(recs) != 2 {
		t.Fatalf("%d records for %d resources, want 2", len(recs), len(got))
	}
	for i, s := range got {
		r := recs[i]
		if r.Path != s.Path || r.Status != 200 || string(r.Body) != string(s.Body) {
			t.Errorf("record %d is %s %d %q, want %s 200 %q", i, r.Path, r.Status, r.Body, s.Path, s.Body)
		}
		sent := x.Sent(s)
		if len(r.Headers) != len(sent) {
			t.Fatalf("record %d holds %d headers, the controller writes %d", i, len(r.Headers), len(sent))
		}
		for j, h := range sent {
			if r.Headers[j].Name != h[0] || r.Headers[j].Value != h[1] {
				t.Errorf("record %d header %d is %v, want %v", i, j, r.Headers[j], h)
			}
		}
	}
	if len(recs[0].Headers) != 3 || len(recs[1].Headers) != 1 {
		t.Errorf("the records hold %d and %d headers, want 3 and 1", len(recs[0].Headers), len(recs[1].Headers))
	}
}

// A failure is a record after the resources, in its error form with the body it has, an error object where it names a
// message; one naming none is not a record.
func TestRecordsFailures(t *testing.T) {
	x, _ := served(map[string]roost.AnswerStyle{"n": {Headers: [][]string{{"Content-Length", "${length}"}}}},
		roost.Res{Path: "/x/t", Style: "n", Text: "words"})
	x.Errors = map[string]roost.ErrorForm{"e": {ContentType: "text/x", Headers: [][]string{{"Content-Type", "${type}"},
		{"Content-Length", "${length}"}, {"Date", "${date}"}}}}
	x.ErrorCodes = roost.ErrorCodes{Code: "B.1.", MessageID: "B.", Message: "failed"}
	x.Failures = []roost.Fail{{Path: "/x/gone", Kind: "e", Status: 404, Body: "none"},
		{Path: "/x/err", Kind: "e", Status: 500, Error: &roost.ErrorObject{Code: "GeneralError", MessageID: "InternalError"}},
		{Path: "/x/bad", Kind: "e", Status: 500, Error: &roost.ErrorObject{Code: "GeneralError", MessageID: "NoSuchMessage"}}}
	recs := x.Records(errobj.For(x))
	if len(recs) != 3 || recs[0].Path != "/x/t" || recs[1].Path != "/x/gone" || recs[2].Path != "/x/err" {
		t.Fatalf("records %+v, want the resource, then the two failures that build", recs)
	}
	gone := recs[1]
	if gone.Status != 404 || string(gone.Body) != "none" || len(gone.Headers) != 3 || gone.Headers[0].Value != "text/x" ||
		gone.Headers[1].Value != "4" || gone.Headers[2].Name != "Date" || strings.Contains(gone.Headers[2].Value, "${") {
		t.Errorf("the failure is %+v", gone)
	}
	if e := recs[2]; e.Status != 500 || !strings.Contains(string(e.Body), "B.1.GeneralError") ||
		e.Headers[1].Value != strconv.Itoa(len(e.Body)) {
		t.Errorf("the failure with an error object is %d %v %s", e.Status, e.Headers, e.Body)
	}
}

// Records are the answerer's records, so the importer reads them with no format between.
func TestRecordsType(t *testing.T) {
	x, _ := served(map[string]roost.AnswerStyle{"n": {Headers: [][]string{{"Content-Length", "${length}"}}}},
		roost.Res{Path: "/x/t", Style: "n", Text: "words"})
	if got := reflect.TypeOf(x.Records(nil)).Elem().String(); got != "answerer.Record" {
		t.Errorf("Records holds %s, want answerer.Record", got)
	}
}
