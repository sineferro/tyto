// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

var epoch = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// held is a controller's capture: its answers by path, its captured not-found answers by form, and its head.
type held struct {
	answers  map[string]controller.Resource
	examples map[profile.Form]controller.Resource
	head     []wire.Header
}

func (h held) Captured(path string) (controller.Resource, bool) {
	r, ok := h.answers[path]
	return r, ok
}

func (held) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }

func (h held) Example(f profile.Form) (controller.Resource, bool) {
	r, ok := h.examples[f]
	return r, ok
}

func (h held) Head() []wire.Header { return h.head }

func hdr(pairs ...string) []wire.Header {
	var out []wire.Header
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, wire.Header{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

var (
	root = controller.Resource{Status: 200, Body: []byte("{\"Id\":\"RootService\",\n  \"Big\":1152921504606846976,\"F\":1.0}"),
		Header: hdr("ETag", `"1"`, "Date", "Mon, 01 Dec 2025 08:00:00 GMT", "Allow", "GET, PATCH", "ETag", `"1"`)}
	gone = controller.Resource{Status: 503, Header: hdr("Retry-After", "5", "Date", "Mon, 01 Dec 2025 08:00:00 GMT"),
		Body: []byte("busy")}
	own  = hdr("Cache-Control", "private", "Content-Type", "application/json; charset=UTF-8", "OData-Version", "4.0")
	page = controller.Resource{Status: 404, Body: []byte("<html>captured page</html>"),
		Header: hdr("Content-Type", "text/html", "X-Frame-Options", "DENY", "Date", "x")}
	wrapped = profile.Errors{
		NotFound: profile.Value[profile.Form]{V: profile.Page},
		Members:  map[string]profile.Value[profile.Form]{"ChassisCollection": {V: profile.Empty}},
		Page:     profile.Value[string]{V: "<html>profile page</html>"},
		Envelope: profile.Value[profile.Envelope]{V: profile.Wrapped},
		Code:     profile.Value[string]{V: "Base.1.4.0."}, MessageID: profile.Value[string]{V: "Base.1.4."},
		NotAllowed: profile.Value[string]{V: "GeneralError"},
	}
	direct = profile.Errors{
		NotFound: profile.Value[profile.Form]{V: profile.Redfish}, Envelope: profile.Value[profile.Envelope]{V: profile.Direct},
		Code: profile.Value[string]{V: "Base.1.6.2."}, MessageID: profile.Value[string]{V: "Base.1.6.2."},
		NotAllowed: profile.Value[string]{V: "ResourceInUse"},
	}
)

func sim(src held, errs profile.Errors) (*controller.Sim, *clock.Driven) {
	clk := clock.NewDriven(epoch)
	s, err := controller.New(src, errs, null.New(clk), clk)
	if err != nil {
		panic(err)
	}
	return s, clk
}

func ask(s *controller.Sim, method, path string) controller.Answer {
	return s.Do(context.Background(), &controller.Request{Method: method, Path: path, RawQuery: "a=b"})
}

// without is h with every header named name left out.
func without(h []wire.Header, name string) []wire.Header {
	return slices.DeleteFunc(slices.Clone(h), func(x wire.Header) bool { return strings.EqualFold(x.Name, name) })
}

func dateOf(t *testing.T, a controller.Answer) time.Time {
	t.Helper()
	var dates []string
	for _, h := range a.Header {
		if strings.EqualFold(h.Name, "Date") {
			dates = append(dates, h.Value)
		}
	}
	if len(dates) != 1 {
		t.Fatalf("head %v has %d Dates, want one", a.Header, len(dates))
	}
	d, err := time.Parse(http.TimeFormat, dates[0])
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func codes(t *testing.T, body []byte) (code, id string) {
	t.Helper()
	var v struct {
		Error map[string]json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%q: %v", body, err)
	}
	var info []struct {
		MessageID string `json:"MessageId"`
	}
	_ = json.Unmarshal(v.Error["@Message.ExtendedInfo"], &info)
	_ = json.Unmarshal(v.Error["code"], &code)
	if len(info) == 1 {
		id = info[0].MessageID
	}
	return code, id
}

func TestAnswer(t *testing.T) {
	src := held{answers: map[string]controller.Resource{"/redfish/v1": root, "/redfish/v1/Gone": gone}, head: own}
	t.Run("a read gets the captured status, head and bytes, the Date the node clock's", func(t *testing.T) {
		s, clk := sim(src, wrapped)
		clk.Advance(90 * time.Second)
		for path, want := range map[string]controller.Resource{"/redfish/v1": root, "/redfish/v1/Gone": gone} {
			got := ask(s, "GET", path)
			if got.Status != want.Status || !reflect.DeepEqual(without(got.Header, "Date"), without(want.Header, "Date")) ||
				string(got.Body) != string(want.Body) {
				t.Errorf("GET %s = %d %v %q, want %d %v %q", path, got.Status, got.Header, got.Body, want.Status, want.Header,
					want.Body)
			}
			if d := dateOf(t, got); !d.Equal(epoch.Add(90 * time.Second)) {
				t.Errorf("GET %s: Date %v, want the clock's %v", path, d, epoch.Add(90*time.Second))
			}
			if i := slices.IndexFunc(got.Header, func(h wire.Header) bool { return h.Name == "Date" }); i != 1 {
				t.Errorf("GET %s: Date at %d, want it where the capture had it", path, i)
			}
		}
	})
	t.Run("a head with no Date gets one at its end", func(t *testing.T) {
		bare := controller.Resource{Status: 200, Header: hdr("A", "1"), Body: []byte("{}")}
		s, _ := sim(held{answers: map[string]controller.Resource{"/x": bare}}, wrapped)
		got := ask(s, "GET", "/x")
		if len(got.Header) != 2 || got.Header[1].Name != "Date" || !dateOf(t, got).Equal(epoch) {
			t.Errorf("GET /x head %v, want A then the clock's Date", got.Header)
		}
	})
	t.Run("a write to a captured failure gets that failure, and changes nothing", func(t *testing.T) {
		s, _ := sim(src, wrapped)
		for _, method := range []string{"PATCH", "PUT", "POST", "DELETE"} {
			if got := ask(s, method, "/redfish/v1/Gone"); got.Status != 503 || string(got.Body) != "busy" {
				t.Errorf("%s /redfish/v1/Gone = %d %q, want the captured 503", method, got.Status, got.Body)
			}
		}
		if got := ask(s, "GET", "/redfish/v1"); string(got.Body) != string(root.Body) {
			t.Errorf("GET after writes = %q, want the captured bytes", got.Body)
		}
	})
	t.Run("a write to a captured resource is refused in the family's form, with its Allow", func(t *testing.T) {
		for name, c := range map[string]struct {
			errs            profile.Errors
			code, id        string
			deleteCode, del string
		}{
			"wrapped": {wrapped, "Base.1.4.0.GeneralError", "Base.1.4.GeneralError",
				"Base.1.4.0.GeneralError", "Base.1.4.ResourceCannotBeDeleted"},
			"direct": {direct, "Base.1.6.2.ResourceInUse", "Base.1.6.2.ResourceInUse",
				"Base.1.6.2.ResourceCannotBeDeleted", "Base.1.6.2.ResourceCannotBeDeleted"},
		} {
			s, _ := sim(src, c.errs)
			for _, method := range []string{"PATCH", "PUT", "POST", "DELETE"} {
				got := ask(s, method, "/redfish/v1")
				code, id := codes(t, got.Body)
				wantCode, wantID := c.code, c.id
				if method == "DELETE" {
					wantCode, wantID = c.deleteCode, c.del
				}
				if got.Status != 405 || code != wantCode || id != wantID {
					t.Errorf("%s: %s = %d %q %q, want 405 %q %q", name, method, got.Status, code, id, wantCode, wantID)
				}
				want := append(slices.Clone(own), wire.Header{Name: "Allow", Value: "GET, PATCH"})
				if !reflect.DeepEqual(without(got.Header, "Date"), want) {
					t.Errorf("%s: %s head %v, want the controller's own and the captured Allow", name, method, got.Header)
				}
			}
		}
	})
	t.Run("a refusal goes out on the head of a captured error object where the capture holds one", func(t *testing.T) {
		failed := controller.Resource{Status: 404, Header: hdr("Content-Type", "application/json; charset=UTF-8", "X-A", "1")}
		withExample := src
		withExample.examples = map[profile.Form]controller.Resource{profile.Redfish: failed}
		s, _ := sim(withExample, wrapped)
		got := ask(s, "PATCH", "/redfish/v1")
		want := append(slices.Clone(failed.Header), wire.Header{Name: "Allow", Value: "GET, PATCH"})
		if got.Status != 405 || !reflect.DeepEqual(without(got.Header, "Date"), want) {
			t.Errorf("PATCH = %d %v, want 405 on the captured error object's head and the Allow", got.Status, got.Header)
		}
	})
	t.Run("the direct envelope sorts its keys and the wrapped keeps the family's order", func(t *testing.T) {
		for errs, want := range map[*profile.Errors]string{&direct: `{"error":{"@Message.ExtendedInfo":[{"@odata.type":`,
			&wrapped: `{"error":{"code":"Base.1.4.0.GeneralError","message":`} {
			s, _ := sim(src, *errs)
			if got := ask(s, "PATCH", "/redfish/v1"); !strings.HasPrefix(string(got.Body), want) {
				t.Errorf("body %s, want it to begin %s", got.Body, want)
			}
		}
	})
	t.Run("a method that is neither a read nor a write is not allowed, with no body, even where nothing was captured",
		func(t *testing.T) {
			s, _ := sim(src, wrapped)
			for _, method := range []string{"HEAD", "OPTIONS", "get", "TRACE"} {
				for _, p := range []string{"/redfish/v1", "/redfish/v1/Gone", "/redfish/v1/Nope"} {
					got := ask(s, method, p)
					if got.Status != 405 || len(got.Body) != 0 || len(without(got.Header, "Date")) != 0 {
						t.Errorf("%s %s = %d %v %q, want a bare 405", method, p, got.Status, got.Header, got.Body)
					}
				}
			}
		})
	t.Run("an action of a captured resource is refused as a write to it; of none it is not found", func(t *testing.T) {
		s, _ := sim(src, wrapped)
		for _, p := range []string{"/redfish/v1/Actions/Service.Reset", "/redfish/v1/Actions/Oem/Vendor.Reset"} {
			if got := ask(s, "POST", p); got.Status != 405 {
				t.Errorf("POST to a captured resource's action %s = %d, want 405", p, got.Status)
			}
		}
		for _, p := range []string{"/redfish/v1/Nope/Actions/X.Y", "/redfish/v1/Gone/Actions/X.Y", "/redfish/v1/Actions/",
			"/redfish/v1/Actions/Oem/", "/redfish/v1/Actions/Oem/A/B", "/redfish/v1/Actions/A/B"} {
			if got := ask(s, "POST", p); got.Status != 404 {
				t.Errorf("POST %s = %d, want 404", p, got.Status)
			}
		}
		if got := ask(s, "GET", "/redfish/v1/Actions/Service.Reset"); got.Status != 404 {
			t.Errorf("GET of an action = %d, want 404", got.Status)
		}
	})
}

// collections are a Chassis collection and another, captured as their types name them.
var collections = map[string]controller.Resource{
	"/redfish/v1/Chassis": {Status: 200, Body: []byte(`{"@odata.type":"#ChassisCollection.ChassisCollection"}`)},
	"/redfish/v1/Systems": {Status: 200, Body: []byte(`{"@odata.type":"#ComputerSystemCollection.ComputerSystemCollection"}`)},
}

func TestNotFound(t *testing.T) {
	t.Run("an unknown path takes the captured answer of the profile's form, head and page", func(t *testing.T) {
		empty := controller.Resource{Status: 404, Header: hdr("X-Empty", "1", "Date", "x")}
		src := held{head: own, answers: collections,
			examples: map[profile.Form]controller.Resource{profile.Page: page, profile.Empty: empty}}
		s, _ := sim(src, wrapped)
		got := ask(s, "GET", "/redfish/v1/Systems/1/Absent")
		if got.Status != 404 || string(got.Body) != string(page.Body) ||
			!reflect.DeepEqual(without(got.Header, "Date"), without(page.Header, "Date")) {
			t.Errorf("unknown path = %d %v %q, want the captured page", got.Status, got.Header, got.Body)
		}
		for _, p := range []string{"/redfish/v1/Chassis/Absent", "/redfish/v1/Chassis/Absent/"} {
			got = ask(s, "PATCH", p)
			if got.Status != 404 || len(got.Body) != 0 || !reflect.DeepEqual(without(got.Header, "Date"), hdr("X-Empty", "1")) {
				t.Errorf("unknown Chassis member %s = %d %v %q, want the captured empty answer", p, got.Status, got.Header,
					got.Body)
			}
		}
		for _, p := range []string{"/redfish/v1/Chassis/1/Absent", "/redfish/v1/Chassis/", "/redfish/v1/ChassisX/1",
			"/redfish/v1/Systems/Absent"} {
			if got := ask(s, "GET", p); string(got.Body) != string(page.Body) {
				t.Errorf("GET %s = %q, want the page: it is no member of a collection the profile names", p, got.Body)
			}
		}
	})
	t.Run("a captured example sent in a coding is sent in it", func(t *testing.T) {
		coded := page
		coded.Coding = "gzip"
		s, _ := sim(held{head: own, answers: collections, examples: map[profile.Form]controller.Resource{profile.Page: coded}},
			wrapped)
		if got := ask(s, "GET", "/redfish/v1/Absent"); got.Status != 404 || got.Coding != "gzip" ||
			string(got.Body) != string(page.Body) {
			t.Errorf("unknown path = %d in coding %q, %q; want the captured page in its coding", got.Status, got.Coding, got.Body)
		}
	})
	t.Run("with no captured example the profile's page goes out on the controller's head", func(t *testing.T) {
		s, _ := sim(held{head: own, answers: collections}, wrapped)
		got := ask(s, "GET", "/redfish/v1/Absent")
		want := hdr("Cache-Control", "private", "Content-Type", "text/html", "OData-Version", "4.0")
		if got.Status != 404 || string(got.Body) != wrapped.Page.V || !reflect.DeepEqual(without(got.Header, "Date"), want) {
			t.Errorf("unknown path = %d %v %q, want the profile's page as HTML", got.Status, got.Header, got.Body)
		}
		got = ask(s, "GET", "/redfish/v1/Chassis/Absent")
		if len(got.Body) != 0 || !reflect.DeepEqual(without(got.Header, "Date"), hdr("Cache-Control", "private",
			"OData-Version", "4.0")) {
			t.Errorf("unknown Chassis member = %v %q, want no body and no Content-Type", got.Header, got.Body)
		}
	})
	t.Run("a Redfish not-found names the resource, on a captured JSON failure's head where there is one", func(t *testing.T) {
		failed := controller.Resource{Status: 404, Header: hdr("Content-Type", "application/json", "Pragma", "no-cache"),
			Body: []byte(`{"error":"another path's"}`)}
		for name, src := range map[string]held{
			"example": {head: own, examples: map[profile.Form]controller.Resource{profile.Redfish: failed}},
			"head":    {head: own},
		} {
			s, _ := sim(src, direct)
			got := ask(s, "GET", "/redfish/v1/Systems/Board_0/Absent")
			code, id := codes(t, got.Body)
			wantHead := own
			if name == "example" {
				wantHead = failed.Header
			}
			if got.Status != 404 || code != "Base.1.6.2.ResourceNotFound" || id != code ||
				!strings.Contains(string(got.Body), `"MessageArgs":["Board_0","Absent"]`) ||
				!reflect.DeepEqual(without(got.Header, "Date"), wantHead) {
				t.Errorf("%s: = %d %v %s, want ResourceNotFound naming Board_0 and Absent", name, got.Status, got.Header,
					got.Body)
			}
		}
	})
}

func TestDated(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("X", 3600))
	got := controller.Dated(hdr("date", "old", "A", "1", "Date", "older"), at)
	want := hdr("date", "Fri, 02 Jan 2026 02:04:05 GMT", "A", "1", "Date", "Fri, 02 Jan 2026 02:04:05 GMT")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Dated = %v, want %v: every Date in place, in GMT", got, want)
	}
	in := hdr("A", "1")
	if got := controller.Dated(in, at); len(got) != 2 || len(in) != 1 {
		t.Errorf("Dated on a head with none = %v (the input now %v), want one appended and the input untouched", got, in)
	}
}

// relayed records what it was asked to relay, and on which instant; it is open unless shut.
type relayed struct {
	paths []string
	at    []time.Time
	shut  bool
}

func (r *relayed) Open(machine.Instant) bool { return !r.shut }

func (*relayed) NotReady() []byte { return nil }

func (*relayed) Queries() profile.Queries { return profile.Queries{} }

func (*relayed) Owner() *controller.Sim { return nil }

func (r *relayed) Relay(_ context.Context, req *controller.Request, view controller.View) controller.Answer {
	r.paths, r.at = append(r.paths, req.Path), append(r.at, view.Machine.Now())
	return controller.Answer{Status: 299}
}

func (r *relayed) Failure(string, int, controller.View) controller.Answer {
	return controller.Answer{Status: 598}
}

func TestWithRelays(t *testing.T) {
	src := held{answers: map[string]controller.Resource{"/redfish/v1": root, "/redfish/v1/Relayed/x": root}, head: own}
	clk := clock.NewDriven(epoch)
	r := &relayed{}
	s, err := controller.New(src, wrapped, null.New(clk), clk, relaying(func(p string) bool {
		return strings.HasPrefix(p, "/redfish/v1/Relayed")
	}, r))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	t.Run("a path the relay owns is relayed, on the controller's own instant, whatever was captured", func(t *testing.T) {
		for _, method := range []string{"GET", "PATCH", "HEAD"} {
			if got := ask(s, method, "/redfish/v1/Relayed/x"); got.Status != 299 {
				t.Errorf("%s of a relayed path = %d, want the relay's answer", method, got.Status)
			}
		}
		if len(r.at) != 3 || !r.at[0].Equal(epoch.Add(time.Minute)) {
			t.Errorf("relayed at %v, want three on the clock's instant", r.at)
		}
	})
	t.Run("any other path is the controller's own", func(t *testing.T) {
		before := len(r.paths)
		if got := ask(s, "GET", "/redfish/v1"); got.Status != 200 || len(r.paths) != before {
			t.Errorf("GET of an own path = %d with %d relayed, want 200 and none", got.Status, len(r.paths)-before)
		}
		if got := ask(s, "GET", "/redfish/v1/Absent"); got.Status != 404 || len(r.paths) != before {
			t.Errorf("GET of an absent own path = %d, want its own 404", got.Status)
		}
	})
	t.Run("while the relay is shut, its paths answer the own not-ready error and are not relayed", func(t *testing.T) {
		r.shut = true
		defer func() { r.shut = false }()
		before := len(r.paths)
		for _, method := range []string{"GET", "PATCH"} {
			got := ask(s, method, "/redfish/v1/Relayed/x")
			want := append(slices.Clone(own), wire.Header{Name: "Date", Value: epoch.Add(time.Minute).Format(http.TimeFormat)})
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if got.Status != 503 || !reflect.DeepEqual(got.Header, want) || json.Unmarshal(got.Body, &body) != nil ||
				body.Error.Code != "Base.1.4.0.GeneralError" {
				t.Errorf("%s of a shut relay's path = %d %v %s, want 503 on the own head", method, got.Status, got.Header,
					got.Body)
			}
		}
		if len(r.paths) != before {
			t.Errorf("a shut relay was asked %v", r.paths[before:])
		}
		if got := ask(s, "GET", "/redfish/v1"); got.Status != 200 {
			t.Errorf("an own path while the relay is shut = %d, want 200", got.Status)
		}
	})
}

// headed is errs with each form in heads given that head, from the manual.
func headed(errs profile.Errors, heads map[profile.Form][][]string) profile.Errors {
	errs.Heads = map[profile.Form]profile.Value[[][]string]{}
	for f, h := range heads {
		errs.Heads[f] = profile.Value[[][]string]{V: h, From: profile.Manual}
	}
	return errs
}

// headOf is pairs as a head dated at the epoch: its Date in its place, or one at its end.
func headOf(pairs [][]string) []wire.Header {
	var out []wire.Header
	for _, p := range pairs {
		out = append(out, wire.Header{Name: p[0], Value: p[1]})
	}
	return controller.Dated(out, epoch)
}

func TestErrorHeads(t *testing.T) {
	redfishHead := [][]string{{"X-Missing", "1"}, {"Date", ""}, {"Content-Type", "application/json"}, {"Content-Length", "0"}}
	pageHead := [][]string{{"Content-Type", "text/plain"}, {"X-Page", "1"}}
	emptyHead := [][]string{{"X-Empty", "1"}}
	heads := map[profile.Form][][]string{profile.Redfish: redfishHead, profile.Page: pageHead, profile.Empty: emptyHead}
	src := held{head: own, answers: maps.Clone(collections)}
	src.answers["/redfish/v1"] = root
	t.Run("an answer not found goes out on its form's head where the capture holds none of that form", func(t *testing.T) {
		for name, c := range map[string]struct {
			errs profile.Errors
			path string
			want [][]string
		}{
			"redfish":                  {direct, "/redfish/v1/Nope", redfishHead},
			"page":                     {wrapped, "/redfish/v1/Nope", pageHead},
			"a member of another form": {wrapped, "/redfish/v1/Chassis/9", emptyHead},
		} {
			s, _ := sim(src, headed(c.errs, heads))
			got := ask(s, "GET", c.path)
			if got.Status != 404 || !reflect.DeepEqual(got.Header, headOf(c.want)) {
				t.Errorf("%s: GET %s = %d %v, want 404 on %v, its Date the clock's", name, c.path, got.Status, got.Header,
					c.want)
			}
		}
	})
	t.Run("the capture's own answer of the form wins over the family's head", func(t *testing.T) {
		captured := controller.Resource{Status: 404, Header: hdr("X-Captured", "1")}
		withExample := src
		withExample.examples = map[profile.Form]controller.Resource{profile.Redfish: captured}
		s, _ := sim(withExample, headed(direct, heads))
		if got := ask(s, "GET", "/redfish/v1/Nope"); !reflect.DeepEqual(without(got.Header, "Date"), captured.Header) {
			t.Errorf("GET = %v, want the captured head %v", got.Header, captured.Header)
		}
	})
	t.Run("a form with no head stated goes out on the controller's own, as before", func(t *testing.T) {
		s, _ := sim(src, headed(direct, map[profile.Form][][]string{profile.Page: pageHead}))
		want := append(slices.Clone(own), wire.Header{Name: "Date", Value: epoch.Format(http.TimeFormat)})
		if got := ask(s, "GET", "/redfish/v1/Nope"); !reflect.DeepEqual(got.Header, want) {
			t.Errorf("GET = %v, want %v", got.Header, want)
		}
	})
	t.Run("a write refusal goes out on the redfish head where the capture holds no Redfish answer not found", func(t *testing.T) {
		s, _ := sim(src, headed(wrapped, heads))
		got := ask(s, "PATCH", "/redfish/v1")
		want := append(headOf(redfishHead), wire.Header{Name: "Allow", Value: "GET, PATCH"})
		if got.Status != 405 || !reflect.DeepEqual(got.Header, want) {
			t.Errorf("PATCH = %d %v, want 405 on %v", got.Status, got.Header, want)
		}
		s, _ = sim(src, headed(wrapped, map[profile.Form][][]string{profile.Page: pageHead}))
		want = append(slices.Clone(own), wire.Header{Name: "Allow", Value: "GET, PATCH"})
		if got := ask(s, "PATCH", "/redfish/v1"); !reflect.DeepEqual(without(got.Header, "Date"), want) {
			t.Errorf("PATCH with only a page head = %v, want the controller's own head %v", got.Header, want)
		}
	})
}

// A captured answer whose body came content-coded, a resource or a failure, is answered in that coding, its body as the
// controller makes it; one that came as it is, in none.
func TestCodedAnswer(t *testing.T) {
	src := qheld(capture())
	coded := src.answers[qSys]
	coded.Coding = "gzip"
	src.answers[qSys] = coded
	const failed = `{"error":"gone"}`
	src.answers[qGone] = controller.Resource{Status: 404, Body: []byte(failed), Coding: "deflate"}
	r := qsimOver(t, src, reader{bodies: capture(), codings: map[string]string{qCPU: "deflate"}}, qServed(2), qbound)
	for _, c := range []struct {
		path, coding string
		status       int
		body         string
	}{{qSys, "gzip", 200, capture()[qSys]}, {qCPUs, "", 200, capture()[qCPUs]}, {qGone, "deflate", 404, failed}} {
		a := r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: c.path})
		if a.Coding != c.coding || a.Status != c.status || string(a.Body) != c.body {
			t.Errorf("GET %s = %d in coding %q, %.80q; want the captured body in coding %q", c.path, a.Status, a.Coding,
				a.Body, c.coding)
		}
	}
	// An answer made from a coded resource is sent in its coding, as the unit codes that resource's answers, and the one
	// member ?only answers with in the member's; a refusal is the controller's own, and goes uncoded.
	for _, c := range []struct {
		path, query, coding string
		status              int
	}{{qSys, "$select=Id", "gzip", 200}, {qSys, "$expand=.", "gzip", 200}, {qCPUs, "only", "deflate", 200},
		{qSys, "$bogus=1", "", 501}} {
		a := r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: c.path, RawQuery: c.query})
		if a.Done != nil {
			a.Done()
		}
		if a.Coding != c.coding || a.Status != c.status {
			t.Errorf("GET %s?%s = %d in coding %q; want %d in coding %q", c.path, c.query, a.Status, a.Coding, c.status,
				c.coding)
		}
	}
}
