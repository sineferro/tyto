// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// lineKeys are the fields every request line of a local trace carries, whatever the request.
var lineKeys = []string{"seq", "t", "label", "conn", "method", "path", "rawPath", "rawQuery", "query", "auth", "reqHeaders",
	"reqHeaderList", "respHeaderList", "respBody", "reqBytes", "respBytes", "status", "respHeaders", "ttfb_ms", "dur_ms",
	"proxy_ms", "absIds", "rewrites"}

// rawLines are the trace's request lines, as JSON objects: those after its header that carry a seq.
func rawLines(t *testing.T, dir string) []map[string]json.RawMessage {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	testkit.Must(t, err)
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, trace.MaxLine)
	var out []map[string]json.RawMessage
	for first := true; sc.Scan(); first = false {
		if first {
			continue
		}
		var m map[string]json.RawMessage
		testkit.Must(t, json.Unmarshal(sc.Bytes(), &m))
		if _, ok := m["seq"]; ok {
			out = append(out, m)
		}
	}
	testkit.Must(t, sc.Err())
	return out
}

func okExchange(t *testing.T, r *rig, raw string) []byte {
	t.Helper()
	got, err := r.exchange(raw)
	if err != nil {
		t.Fatalf("%q: %v", strings.SplitN(raw, "\r\n", 2)[0], err)
	}
	return got
}

func TestRecordFormat(t *testing.T) {
	t.Run("T-REC-022", func(t *testing.T) {
		t.Run("the first line holds format, proxy version, mode, label, start, key fingerprint and upstream", func(t *testing.T) {
			r := newRig(t, script(), nil)
			served := fingerprint(r.dial().ConnectionState().PeerCertificates[0].Raw)
			tr := r.finish()
			want := trace.Header{Format: trace.Format, Proxy: "tyto record " + version.String(), Mode: "local", Label: label,
				Start: epoch, DownstreamSHA256: served, Upstream: r.bmc.Addr(), Intent: "write"}
			if !tr.Header.Start.Equal(want.Start) {
				t.Errorf("start %v, want %v", tr.Header.Start, want.Start)
			}
			got := tr.Header
			got.Start, want.Start = time.Time{}, time.Time{}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("header %+v, want %+v", got, want)
			}
		})
		t.Run("another run's header is its own: its label and its start on the driven clock", func(t *testing.T) {
			r := setup(t, script())
			r.clk.Advance(time.Hour)
			r.proxy.Label = "exporter"
			r.start()
			tr := r.finish()
			if tr.Header.Label != "exporter" || !tr.Header.Start.Equal(epoch.Add(time.Hour)) {
				t.Errorf("header %+v, want label exporter and start %v", tr.Header, epoch.Add(time.Hour))
			}
		})
	})
	t.Run("T-REC-024", func(t *testing.T) {
		t.Run("Redfish query values are recorded as sent, other parameters by name alone", func(t *testing.T) {
			r := newRig(t, script(), nil)
			queries := map[string][]trace.Param{
				"$expand=.($levels=2)":           {{Name: "$expand", Value: text(".($levels=2)")}},
				"$select=Id,Name":                {{Name: "$select", Value: text("Id,Name")}},
				"$top=2&$skip=1":                 {{Name: "$top", Value: text("2")}, {Name: "$skip", Value: text("1")}},
				"$expand=%2A%28%24levels%3D1%29": {{Name: "$expand", Value: text("%2A%28%24levels%3D1%29")}},
				"serial=S-PLANTED-0001":          {{Name: "serial"}},
				"$filter=SerialNumber%20eq%20%27S-PLANTED-0002%27&$top=1": {{Name: "$filter"},
					{Name: "$top", Value: text("1")}},
				// A parameter sent with no value has none; one sent with an empty value has that.
				"only":             {{Name: "only"}},
				"only=":            {{Name: "only", Value: text("")}},
				"$top=1&&$skip=2&": {{Name: "$top", Value: text("1")}, {Name: "$skip", Value: text("2")}},
				"Only=1&$TOP=2":    {{Name: "Only"}, {Name: "$TOP"}},
			}
			for q := range queries {
				okExchange(t, r, get("/redfish/v1/Systems?"+q, r.run.Addr()))
			}
			tr := r.finish()
			for _, l := range tr.Lines {
				q := string(l.RawQuery)
				want, ok := queries[q]
				if !ok {
					t.Errorf("a line with raw query %q", q)
					continue
				}
				if !reflect.DeepEqual(l.Query, want) {
					t.Errorf("?%s recorded as %s, want %s", q, params(l.Query), params(want))
				}
			}
			if len(tr.Lines) != len(queries) {
				t.Errorf("%d lines, want %d", len(tr.Lines), len(queries))
			}
		})
	})
	t.Run("T-REC-027", func(t *testing.T) {
		const serial = "S-PLANTED-0001"
		sc := script(
			answer("POST", "/redfish/v1/Chassis", 201, "",
				wire.Header{Name: "Location", Value: "https://bmc.example/redfish/v1/Chassis/" + serial}),
			answer("POST", "/redfish/v1/Managers", 201, "", wire.Header{Name: "Location", Value: "/redfish/v1/Managers/BMC"}))
		rules := func(p *record.Proxy) { p.PathRules = []string{`^S-PLANTED-[0-9]{4}$`} }
		t.Run("a Location carrying a planted serial is templated, as is the path that follows it", func(t *testing.T) {
			r := newRig(t, sc, rules)
			okExchange(t, r, request("POST", "/redfish/v1/Chassis", r.run.Addr(), "{}"))
			okExchange(t, r, get("/redfish/v1/Chassis/"+serial, r.run.Addr()))
			tr := r.finish()
			post, follow := lineFor(t, tr, "POST", "/redfish/v1/Chassis"), lineFor(t, tr, "GET", "/redfish/v1/Chassis/"+serial)
			if post.RespHeaders.Location != "/redfish/v1/Chassis/{id1}" || follow.Path != "/redfish/v1/Chassis/{id1}" {
				t.Errorf("location %q, path %q; want both /redfish/v1/Chassis/{id1}", post.RespHeaders.Location, follow.Path)
			}
			for _, l := range []trace.Line{post, follow} {
				if strings.Contains(string(l.Path)+string(l.RespHeaders.Location), serial) {
					t.Errorf("%s %s keeps the serial in its templated fields", l.Method, l.RawPath)
				}
			}
		})
	})
	t.Run("T-REC-028", func(t *testing.T) {
		const monA, monB = "/redfish/v1/TaskService/TaskMonitors/a", "/redfish/v1/TaskService/TaskMonitors/b"
		var rules []stubbmc.Rule
		rules = append(rules,
			answer("POST", system+"/Actions/A", 202, "", wire.Header{Name: "Location", Value: monA}),
			answer("POST", system+"/Actions/B", 202, "", wire.Header{Name: "Location", Value: "https://bmc.example" + monB}),
			answer("POST", system+"/Actions/C", 200, "",
				wire.Header{Name: "Location", Value: "/redfish/v1/TaskService/TaskMonitors/c"}))
		for _, mon := range []string{monA, monB} {
			rules = append(rules, nth(answer("GET", mon, 202, ""), 1), nth(answer("GET", mon, 202, ""), 2),
				nth(answer("GET", mon, 200, `{"TaskState":"Completed"}`), 3))
		}
		t.Run("each poll of two concurrent tasks points to the request that created its task", func(t *testing.T) {
			r := newRig(t, script(rules...), nil)
			okExchange(t, r, request("POST", system+"/Actions/A", r.run.Addr(), "{}"))
			okExchange(t, r, request("POST", system+"/Actions/B", r.run.Addr(), "{}"))
			for range 3 {
				okExchange(t, r, get(monA, r.run.Addr()))
				okExchange(t, r, get(monB, r.run.Addr()))
			}
			tr := r.finish()
			created := map[string]int{monA: lineFor(t, tr, "POST", system+"/Actions/A").Seq,
				monB: lineFor(t, tr, "POST", system+"/Actions/B").Seq}
			polls := 0
			for _, l := range tr.Lines {
				want, ok := created[string(l.RawPath)]
				if !ok {
					if l.TaskOf != 0 {
						t.Errorf("%s %s: taskOf %d, want none", l.Method, l.RawPath, l.TaskOf)
					}
					continue
				}
				polls++
				if l.TaskOf != want {
					t.Errorf("poll %d of %s: taskOf %d, want %d", l.Seq, l.RawPath, l.TaskOf, want)
				}
			}
			if polls != 6 {
				t.Errorf("%d polls recorded, want 6", polls)
			}
		})
		t.Run("a monitor a later task is given again points to that task's request", func(t *testing.T) {
			r := newRig(t, script(rules...), nil)
			okExchange(t, r, request("POST", system+"/Actions/A", r.run.Addr(), "{}"))
			okExchange(t, r, get(monA, r.run.Addr()))
			okExchange(t, r, request("POST", system+"/Actions/A", r.run.Addr(), "{}"))
			okExchange(t, r, get(monA, r.run.Addr()))
			tr := r.finish()
			var polls []int
			for _, l := range tr.Lines {
				if string(l.RawPath) == monA {
					polls = append(polls, l.TaskOf)
				}
			}
			if !slices.Equal(polls, []int{1, 3}) {
				t.Errorf("the polls link to %v, want 1 then 3", polls)
			}
		})
		t.Run("a Location on an answer that is not 202, and a monitor nothing created, link nothing", func(t *testing.T) {
			r := newRig(t, script(rules...), nil)
			okExchange(t, r, request("POST", system+"/Actions/C", r.run.Addr(), "{}"))
			okExchange(t, r, get("/redfish/v1/TaskService/TaskMonitors/c", r.run.Addr()))
			okExchange(t, r, get(monA, r.run.Addr()))
			tr := r.finish()
			for _, l := range tr.Lines {
				if l.TaskOf != 0 {
					t.Errorf("%s %s: taskOf %d, want none", l.Method, l.RawPath, l.TaskOf)
				}
			}
		})
	})
	t.Run("T-REC-230", func(t *testing.T) {
		body200, body400 := `{"@odata.id":"/redfish/v1/Basic", "Id" : "1"}`,
			`{"error":{"code":"Base.1.0.PropertyValueError","@Message.ExtendedInfo":[{"MessageArgs":["N3w-fake-pass"]}]}}`
		basic := append(oddHeaders(), wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body200))})
		sc := func() *stubbmc.Script {
			return script(
				stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Basic"}, Respond: stubbmc.Respond{Status: 200,
					Reason: "OK", Headers: basic, Body: []byte(body200)}},
				answer("GET", "/redfish/v1/Token", 200, `{}`, wire.Header{Name: "Content-Type", Value: "application/json"}),
				answer("GET", "/redfish/v1/Cookie", 200, `{}`, wire.Header{Name: "Set-Cookie", Value: "sid=new; Secure"}),
				answer("PATCH", "/redfish/v1/AccountService/Accounts/2", 400, body400,
					wire.Header{Name: "Content-Type", Value: "application/json"}),
				answer("POST", "/redfish/v1/Redirect", 302, "", wire.Header{Name: "Location",
					Value: "https://bmc.example/redfish/v1/Systems/1"}))
		}
		t.Run("header lists verbatim, credentials included, and every body hash-identical in a sidecar", func(t *testing.T) {
			r := newRig(t, sc(), nil)
			host := r.run.Addr()
			patch := `{"Password": "N3w-fake-pass"}`
			reqs := []struct {
				raw, method, path, auth string
				status                  int
				reqBody, respBody       string
				respHeaders             []wire.Header
			}{
				{get("/redfish/v1/Basic", host, append([]string{"Authorization: Basic YWRtaW46ZmFrZS1wYXNz"}, oddRequest...)...),
					"GET", "/redfish/v1/Basic", "basic", 200, "", body200, basic},
				{get("/redfish/v1/Token", host, "X-Auth-Token: 0123456789abcdef"), "GET", "/redfish/v1/Token", "session", 200, "",
					`{}`, []wire.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Length", Value: "2"}}},
				{get("/redfish/v1/Cookie", host, "Cookie: sid=abc; theme=dark"), "GET", "/redfish/v1/Cookie", "session", 200, "",
					`{}`,
					[]wire.Header{{Name: "Set-Cookie", Value: "sid=new; Secure"}, {Name: "Content-Length", Value: "2"}}},
				{request("PATCH", "/redfish/v1/AccountService/Accounts/2", host, patch, "X-Auth-Token: 0123456789abcdef",
					`If-Match: "77"`, "Content-Type: application/json"), "PATCH", "/redfish/v1/AccountService/Accounts/2",
					"session",
					400, patch, body400, []wire.Header{{Name: "Content-Type", Value: "application/json"},
						{Name: "Content-Length", Value: strconv.Itoa(len(body400))}}},
				{request("POST", "/redfish/v1/Redirect", host, "{}", "Content-Type: application/json"), "POST",
					"/redfish/v1/Redirect", "none", 302, "{}", "", []wire.Header{{Name: "Location",
						Value: "https://bmc.example/redfish/v1/Systems/1"}, {Name: "Content-Length", Value: "0"}}},
			}
			for _, q := range reqs {
				okExchange(t, r, q.raw)
			}
			tr := r.finish()
			for _, q := range reqs {
				l := lineFor(t, tr, q.method, q.path)
				if want := sentFields(q.raw); !reflect.DeepEqual(l.ReqHeaderList, want) {
					t.Errorf("%s %s: request headers\n%q\nwant\n%q", q.method, q.path, l.ReqHeaderList, want)
				}
				if want := fields(q.respHeaders); !reflect.DeepEqual(l.RespHeaderList, want) {
					t.Errorf("%s %s: response headers\n%q\nwant\n%q", q.method, q.path, l.RespHeaderList, want)
				}
				if l.Status != (trace.Status{Code: q.status}) || q.auth != "" && l.Auth != q.auth {
					t.Errorf("%s %s: status %+v auth %s, want %d %s", q.method, q.path, l.Status, l.Auth, q.status, q.auth)
				}
				checkBody(t, r.out, "response", l.RespBody, q.respBody)
				if q.reqBody != "" {
					checkBody(t, r.out, "request", l.ReqBody, q.reqBody)
				} else if l.ReqBody != nil {
					t.Errorf("%s %s: a request body recorded for a request that had none", q.method, q.path)
				}
			}
			p := lineFor(t, tr, "PATCH", "/redfish/v1/AccountService/Accounts/2")
			if !p.ReqHeaders.IfMatch || p.ReqHeaders.IfNoneMatch || p.ReqHeaders.ContentType != "application/json" {
				t.Errorf("the PATCH's request flags %+v", p.ReqHeaders)
			}
			if b := lineFor(t, tr, "GET", "/redfish/v1/Basic"); !b.RespHeaders.ETag || b.RespHeaders.RetryAfter != "" {
				t.Errorf("the GET's response flags %+v", b.RespHeaders)
			}
		})
		t.Run("an upload, or a body over 1 MiB, is recorded by hash, length, type and parts, never stored", func(t *testing.T) {
			const push, multi = "/redfish/v1/UpdateService/push", "/redfish/v1/UpdateService/upload"
			update := `{"@odata.id":"/redfish/v1/UpdateService","HttpPushUri":"` + push +
				`","MultipartHttpPushUri":"https://bmc.example` + multi + `"}`
			r := newRig(t, script(answer("GET", "/redfish/v1/UpdateService", 200, update,
				wire.Header{Name: "Content-Type", Value: "application/json"}),
				answer("POST", multi, 202, ""), answer("POST", push, 202, ""), answer("POST", "/redfish/v1/Big", 400, "")), nil)
			host := r.run.Addr()
			okExchange(t, r, get("/redfish/v1/UpdateService", host))
			mp, mpType, file := multipart(8<<10, "FIRMWARE-UPLOADED")
			okExchange(t, r, request("POST", multi, host, string(mp), "Content-Type: "+mpType))
			pushed := strings.Repeat("FIRMWARE-PUSHED", 300)
			okExchange(t, r, request("POST", push, host, pushed, "Content-Type: application/octet-stream"))
			over := strings.Repeat("o", 1<<20+1)
			okExchange(t, r, request("PUT", "/redfish/v1/Big", host, over, "Content-Type: application/octet-stream"))
			at := strings.Repeat("a", 1<<20)
			okExchange(t, r, request("POST", "/redfish/v1/Big", host, at, "Content-Type: application/octet-stream"))
			tr := r.finish()

			l := lineFor(t, tr, "POST", multi)
			b := l.ReqBody
			if b == nil || b.File != "" || b.Stored != 0 || b.Len != int64(len(mp)) || b.SHA256 != sum(mp) ||
				string(b.Type) != mpType || b.Reason != trace.ReasonUpload || b.Truncated {
				t.Fatalf("the multipart upload recorded as %+v", b)
			}
			settings := "{\"Targets\":[]}"
			wantParts := []trace.Part{
				{Headers: []trace.Field{{Name: "Content-Disposition", Value: `form-data; name="UpdateParameters"`},
					{Name: "Content-Type", Value: "application/json"}}, Len: int64(len(settings)), SHA256: sum([]byte(settings))},
				{Headers: []trace.Field{{Name: "Content-Disposition", Value: `form-data; name="UpdateFile"; filename="fw.bin"`},
					{Name: "Content-Type", Value: "application/octet-stream"}}},
			}
			if len(b.Parts) != 2 || !reflect.DeepEqual(b.Parts[0].Headers, wantParts[0].Headers) ||
				b.Parts[0].Len != wantParts[0].Len || b.Parts[0].SHA256 != wantParts[0].SHA256 ||
				!reflect.DeepEqual(b.Parts[1].Headers, wantParts[1].Headers) ||
				b.Parts[1].File != "" || b.Parts[1].Len != int64(len(file)) || b.Parts[1].SHA256 != sum(file) ||
				b.Parts[1].Reason != trace.ReasonUpload || b.Parts[0].Reason != "" {
				t.Fatalf("parts %+v, want %+v", b.Parts, wantParts)
			}
			if got := sidecar(t, r.out, &trace.Body{File: b.Parts[0].File}); string(got) != settings {
				t.Errorf("the parameters part is stored as %q, want it whole", got)
			}
			for _, c := range []struct {
				method, path, sent, reason string
			}{{"POST", push, pushed, trace.ReasonUpload}, {"PUT", "/redfish/v1/Big", over, trace.ReasonSize}} {
				b := lineFor(t, tr, c.method, c.path).ReqBody
				if b == nil || b.File != "" || b.Stored != 0 || b.Len != int64(len(c.sent)) || b.SHA256 != sum([]byte(c.sent)) ||
					b.Type != "application/octet-stream" || len(b.Parts) != 0 || b.Reason != c.reason || b.Truncated {
					t.Errorf("%s %s recorded as %+v", c.method, c.path, b)
				}
			}
			checkBody(t, r.out, "request", lineFor(t, tr, "POST", "/redfish/v1/Big").ReqBody, at)
			nowhere(t, r.out, "FIRMWARE-UPLOADED", "FIRMWARE-PUSHED", strings.Repeat("o", 64))
		})
		t.Run("a small multipart body to a path no answer named for uploads is stored whole", func(t *testing.T) {
			r := newRig(t, script(answer("POST", "/redfish/v1/Other", 400, "")), nil)
			mp, mpType, _ := multipart(8<<10, "NOT-AN-UPLOAD")
			okExchange(t, r, request("POST", "/redfish/v1/Other", r.run.Addr(), string(mp), "Content-Type: "+mpType))
			tr := r.finish()
			checkBody(t, r.out, "request", lineFor(t, tr, "POST", "/redfish/v1/Other").ReqBody, string(mp))
		})
		t.Run("a body past the cap reaches the client whole and is stored to the cap, flagged", func(t *testing.T) {
			large := strings.Repeat("0123456789abcdef", 256)
			r := newRig(t, script(answer("GET", "/redfish/v1/Large", 200, large)), func(p *record.Proxy) { p.Limits.Body = 1024 })
			got := okExchange(t, r, get("/redfish/v1/Large", r.run.Addr()))
			if !bytes.HasSuffix(got, []byte("\r\n\r\n"+large)) {
				t.Errorf("the client got %d bytes, not the whole body", len(got))
			}
			tr := r.finish()
			b := lineFor(t, tr, "GET", "/redfish/v1/Large").RespBody
			if b == nil || b.Len != int64(len(large)) || b.SHA256 != sum([]byte(large)) || b.Stored != 1024 || !b.Truncated {
				t.Fatalf("recorded as %+v", b)
			}
			if got := sidecar(t, r.out, b); string(got) != large[:1024] {
				t.Errorf("the sidecar holds %d bytes, want the first 1024", len(got))
			}
		})
		t.Run("the run's cap bounds what all sidecars hold, and the client still gets every byte", func(t *testing.T) {
			body := strings.Repeat("z", 1200)
			r := newRig(t, script(answer("GET", "/redfish/v1/Z", 200, body)), func(p *record.Proxy) { p.Limits.Stored = 3000 })
			for range 3 {
				if got := okExchange(t, r, get("/redfish/v1/Z", r.run.Addr())); !bytes.HasSuffix(got, []byte("\r\n\r\n"+body)) {
					t.Errorf("the client got %d bytes, not the whole body", len(got))
				}
			}
			tr := r.finish()
			for _, l := range tr.Lines {
				b := l.RespBody
				if b == nil || b.Len != 1200 || b.SHA256 != sum([]byte(body)) {
					t.Fatalf("line %d recorded as %+v", l.Seq, b)
				}
				want, cut := int64(1200), false
				if l.Seq == 3 {
					want, cut = 600, true
				}
				if b.Stored != want || b.Truncated != cut || int64(len(sidecar(t, r.out, b))) != want {
					t.Errorf("line %d stored %d (truncated %v), want %d (%v): the run's 3000 are used up in order",
						l.Seq, b.Stored, b.Truncated, want, cut)
				}
			}
		})
		t.Run("with no limits given a body is stored to the default cap", func(t *testing.T) {
			huge := strings.Repeat("h", 64<<20+1)
			r := newRig(t, script(answer("GET", "/redfish/v1/Huge", 200, huge)), nil)
			c := r.sent(get("/redfish/v1/Huge", r.run.Addr()))
			if n, err := io.Copy(io.Discard, c); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) || n < int64(len(huge)) {
				t.Fatalf("the client got %d bytes (%v)", n, err)
			}
			tr := r.finish()
			b := lineFor(t, tr, "GET", "/redfish/v1/Huge").RespBody
			if b == nil || b.Len != int64(len(huge)) || b.Stored != 64<<20 || !b.Truncated || b.SHA256 != sum([]byte(huge)) {
				t.Errorf("recorded as %+v", b)
			}
		})
		t.Run("a chunked answer is stored decoded, its wire bytes counted and its trailer recorded", func(t *testing.T) {
			r := newRig(t, script(stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Chunked"},
				Raw: &stubbmc.Raw{Bytes: []byte(chunkedAnswer), End: stubbmc.RawClose}}), nil)
			okExchange(t, r, get("/redfish/v1/Chunked", r.run.Addr()))
			tr := r.finish()
			l := lineFor(t, tr, "GET", "/redfish/v1/Chunked")
			checkBody(t, r.out, "response", l.RespBody, chunkedPayload)
			_, wireBody, _ := strings.Cut(chunkedAnswer, "\r\n\r\n")
			if l.RespBytes != int64(len(wireBody)) {
				t.Errorf("respBytes %d, want the %d on the wire", l.RespBytes, len(wireBody))
			}
			want := []trace.Field{{Name: "X-Trailer", Value: "t"}}
			if !reflect.DeepEqual(l.Trailers, want) || len(l.RespHeaderList) != 2 {
				t.Errorf("trailers %q, headers %q", l.Trailers, l.RespHeaderList)
			}
		})
		t.Run("upload targets are learned from 2xx JSON GET answers alone, by path, at most 16", func(t *testing.T) {
			many := `{"Members":[`
			for i := 1; i <= 16; i++ {
				many += `{"HttpPushUri":"/redfish/v1/m` + strconv.Itoa(i) + `"},`
			}
			many = strings.TrimSuffix(many, ",") + "]}"
			split := answer("GET", "/redfish/v1/UpdateService", 200,
				`{"MultipartHttpPushUri":"https://bmc.example/redfish/v1/up1"}`,
				wire.Header{Name: "Content-Type", Value: "application/json"})
			// The key arrives a few bytes at a time, split across reads.
			split.Respond.Trickle = &stubbmc.Trickle{Bytes: 5, Every: time.Second}
			jsonType := wire.Header{Name: "Content-Type", Value: "application/json"}
			r := newRig(t, script(split,
				answer("GET", "/redfish/v1/Text", 200, `{"HttpPushUri":"/redfish/v1/up2"}`, wire.Header{Name: "Content-Type",
					Value: "text/plain"}),
				answer("GET", "/redfish/v1/Gone", 404, `{"HttpPushUri":"/redfish/v1/up3"}`, jsonType),
				answer("POST", "/redfish/v1/Made", 200, `{"HttpPushUri":"/redfish/v1/up4"}`, jsonType),
				answer("GET", "/redfish/v1/Many", 200, many, jsonType)), nil)
			c := r.dial()
			r.pump(func() { _, _ = converse(c, get("/redfish/v1/UpdateService", r.run.Addr())) })
			okExchange(t, r, get("/redfish/v1/Text", r.run.Addr()))
			okExchange(t, r, get("/redfish/v1/Gone", r.run.Addr()))
			okExchange(t, r, request("POST", "/redfish/v1/Made", r.run.Addr(), "{}"))
			okExchange(t, r, get("/redfish/v1/Many", r.run.Addr()))
			small := strings.Repeat("f", 100)
			targets := []string{"/redfish/v1/up1", "/redfish/v1/up2", "/redfish/v1/up3", "/redfish/v1/up4", "/redfish/v1/m15",
				"/redfish/v1/m16"}
			for _, p := range targets {
				okExchange(t, r, request("POST", p, r.run.Addr(), small, "Content-Type: application/octet-stream"))
			}
			tr := r.finish()
			for _, p := range targets {
				b := lineFor(t, tr, "POST", p).ReqBody
				// up1 and the first fifteen of Many fill the sixteen.
				learned := p == "/redfish/v1/up1" || p == "/redfish/v1/m15"
				if learned && (b == nil || b.File != "" || b.Reason != trace.ReasonUpload) {
					t.Errorf("POST %s, a learned target, recorded as %+v", p, b)
				}
				if !learned {
					checkBody(t, r.out, "request to "+p, b, small)
				}
			}
		})
		t.Run("an upload of thousands of parts, or with no closing boundary, is relayed whole, never stored", func(t *testing.T) {
			const up = "/redfish/v1/UpdateService/upload"
			update := `{"MultipartHttpPushUri":"` + up + `"}`
			r := newRig(t, script(answer("GET", "/redfish/v1/UpdateService", 200, update,
				wire.Header{Name: "Content-Type", Value: "application/json"}), answer("POST", up, 202, "")), nil)
			okExchange(t, r, get("/redfish/v1/UpdateService", r.run.Addr()))
			var many strings.Builder
			for i := range 3000 {
				fmt.Fprintf(&many, "--b\r\nContent-Disposition: form-data; name=\"p%d\"\r\n\r\nv%d\r\n", i, i)
			}
			many.WriteString("--b--\r\n")
			open := "--b\r\nContent-Disposition: form-data; name=\"UpdateFile\"; filename=\"f\"\r\n\r\n" +
				strings.Repeat("u", 4096)
			params := "--b\r\nContent-Disposition: form-data; name=\"UpdateParameters\"\r\n\r\n" + strings.Repeat("j", 1<<20+1) +
				"\r\n--b\r\nContent-Disposition: form-data; name=\"UpdateFile\"; filename=\"f\"\r\n\r\nFW\r\n--b--\r\n"
			bodies := []string{many.String(), open, params}
			for _, body := range bodies {
				okExchange(t, r, request("POST", up, r.run.Addr(), body, "Content-Type: multipart/form-data; boundary=b"))
			}
			log := r.bmc.Log()
			for i, body := range bodies {
				if e := log[i+1]; e.BodySHA256 != sum([]byte(body)) {
					t.Errorf("upload %d reached the stub altered", i+1)
				}
			}
			tr := r.finish()
			var lines []trace.Line
			for _, l := range tr.Lines {
				if string(l.Method) == "POST" {
					lines = append(lines, l)
				}
			}
			slices.SortFunc(lines, func(a, b trace.Line) int { return a.Seq - b.Seq })
			for i, l := range lines {
				b := l.ReqBody
				if b == nil || b.File != "" || b.Len != int64(len(bodies[i])) || b.SHA256 != sum([]byte(bodies[i])) ||
					b.Reason != trace.ReasonUpload {
					t.Errorf("upload %d recorded as %+v", i+1, b)
				}
			}
			if n := len(lines[0].ReqBody.Parts); n != trace.MaxParts {
				t.Errorf("thousands of parts recorded as %d, want the first %d", n, trace.MaxParts)
			}
			if p := lines[2].ReqBody.Parts; len(p) != 2 || p[0].File != "" || p[0].Reason != trace.ReasonSize ||
				p[0].Len != 1<<20+1 || p[1].Reason != trace.ReasonUpload {
				t.Errorf("a parameters part over 1 MiB recorded as %+v", p)
			}
		})
	})
}

// checkBody checks b is body, stored whole.
func checkBody(t *testing.T, dir, what string, b *trace.Body, body string) {
	t.Helper()
	if b == nil {
		t.Errorf("no %s body recorded", what)
		return
	}
	if b.Len != int64(len(body)) || b.SHA256 != sum([]byte(body)) || b.Stored != b.Len || b.Truncated {
		t.Errorf("the %s body recorded as %+v, want %d bytes stored whole", what, b, len(body))
	}
	if got := sidecar(t, dir, b); string(got) != body {
		t.Errorf("the %s sidecar holds %q, want %q", what, got, body)
	}
}

func text(s string) *trace.Text {
	v := trace.Text(s)
	return &v
}

func params(ps []trace.Param) string {
	var b strings.Builder
	for _, p := range ps {
		b.WriteString("[" + string(p.Name))
		if p.Value != nil {
			b.WriteString("=" + string(*p.Value))
		}
		b.WriteString("]")
	}
	return b.String()
}
