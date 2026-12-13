// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// clientPlanted is what a hostile client puts where an answer might quote it.
const clientPlanted = "QUOTED-BY-THE-CLIENT"

// oddRequest are header lines a client may send that a canonicalising proxy would change.
var oddRequest = []string{"x-CuStOm: a", "X-Dup: 1", "X-Dup: 2", "X-Spaced:   padded  ", "X-Obs: caf\xe9", "OData-Version: 4.0"}

// oddHeaders are response header lines a canonicalising proxy would change.
func oddHeaders() []wire.Header {
	return []wire.Header{{Name: "content-TYPE", Value: "application/json"}, {Name: "x-dup", Value: "1"},
		{Name: "X-Dup", Value: "2"}, {Name: "X-Spaced", Value: "padded", Raw: "X-Spaced:   padded  "},
		{Name: "X-Obs", Value: "\xff\xfe"}, {Name: "ETag", Value: `W/"1"`}}
}

func TestTransparency(t *testing.T) {
	t.Run("T-REC-001", func(t *testing.T) {
		t.Run("a walk of the mockup reaches the client and the stub byte for byte as it does directly", func(t *testing.T) {
			sc := func() *stubbmc.Script {
				return script(answer("GET", "/redfish/v1/Odd", 200, `{"a": 1 }`, oddHeaders()...),
					answer("POST", system+"/Actions/ComputerSystem.Reset", 204, ""))
			}
			p := newPair(t, sc, nil)
			queue, seen := []string{"/redfish/v1/"}, map[string]bool{"/redfish/v1/": true}
			for walked := 0; len(queue) > 0 && walked < 25; walked++ {
				target := queue[0]
				queue = queue[1:]
				d, got := p.both(func(host string) string { return get(target, host, oddRequest...) })
				if !bytes.Equal(got, d) {
					t.Errorf("GET %s through the proxy:\n%q\nwant\n%q", target, got, d)
				}
				for _, l := range links(d) {
					if !seen[l] {
						seen[l] = true
						queue = append(queue, l)
					}
				}
			}
			if len(seen) < 10 {
				t.Fatalf("the walk saw %d resources; the mockup links more", len(seen))
			}
			for _, raw := range []func(string) string{
				func(h string) string { return get("/redfish/v1/Odd", h, oddRequest...) },
				func(h string) string { return get("/redfish/v1/Nowhere", h) },
				func(h string) string { return get("/redfish/v1/$metadata", h) },
				func(h string) string { return get("/redfish/v1/Systems?$top=1&x=%2F", h) },
				func(h string) string { return request("HEAD", "/redfish/v1/", h, "") },
				func(h string) string {
					return request("POST", system+"/Actions/ComputerSystem.Reset", h, `{"ResetType": "On"}`,
						"Content-Type: application/json")
				},
			} {
				if d, got := p.both(raw); !bytes.Equal(got, d) {
					t.Errorf("through the proxy:\n%q\nwant\n%q", got, d)
				}
			}
			p.sameArrivals()
			p.finish()
		})
		t.Run("the walk on one kept connection, a POST mid-way and a pipelined pair, matches direct", func(t *testing.T) {
			sc := func() *stubbmc.Script { return script(answer("POST", system+"/Actions/ComputerSystem.Reset", 204, "")) }
			p := newPair(t, sc, nil)
			keep := func(target, host string) string {
				return "GET " + target + " HTTP/1.1\r\nHost: " + host + "\r\n" + strings.Join(oddRequest, "\r\n") + "\r\n\r\n"
			}
			post := func(host string) string {
				return "POST " + system + "/Actions/ComputerSystem.Reset HTTP/1.1\r\nHost: " + host +
					"\r\nContent-Type: application/json\r\nContent-Length: 19\r\n\r\n{\"ResetType\": \"On\"}"
			}
			root := direct(t, p.direct, get("/redfish/v1/", p.direct.Addr()))
			// The same read through the proxy, so both stubs log the same requests.
			if _, err := p.exchange(get("/redfish/v1/", p.run.Addr())); err != nil {
				t.Fatal(err)
			}
			targets := append([]string{"/redfish/v1/"}, links(root)...)
			// steps are what the client writes at once, each with the methods of the answers it then reads.
			type step struct {
				write   func(host string) string
				methods []string
			}
			var steps []step
			for i, target := range targets {
				steps = append(steps, step{func(h string) string { return keep(target, h) }, []string{"GET"}})
				if i == len(targets)/2 {
					steps = append(steps, step{post, []string{"POST"}},
						step{func(h string) string { return keep("/redfish/v1/Systems", h) + keep("/redfish/v1/Chassis", h) },
							[]string{"GET", "GET"}})
				}
			}
			walk := func(c net.Conn, host string) [][]byte {
				bounded(t, c)
				br := bufio.NewReader(c)
				var out [][]byte
				for _, st := range steps {
					send(t, c, st.write(host))
					for _, m := range st.methods {
						out = append(out, frameOne(t, br, m))
					}
				}
				return out
			}
			dc, err := tls.Dial("tcp", p.direct.Addr(), &tls.Config{InsecureSkipVerify: true})
			testkit.Must(t, err)
			defer dc.Close()
			want, got := walk(dc, p.direct.Addr()), walk(p.dial(), p.run.Addr())
			for i := range want {
				if !bytes.Equal(got[i], want[i]) {
					t.Errorf("answer %d on the kept connection:\n%q\nwant\n%q", i+1, got[i], want[i])
				}
			}
			p.sameArrivals()
			conns := map[int]bool{}
			for _, e := range p.bmc.Log()[1:] {
				conns[e.ConnID] = true
			}
			if len(conns) != 1 {
				t.Errorf("one kept client connection reached the stub on %d connections", len(conns))
			}
			p.finish()
		})
		t.Run("a request wire cannot frame is answered 400 without quoting it, and never forwarded", func(t *testing.T) {
			r := newRig(t, script(), nil)
			many := "GET /redfish/v1/ HTTP/1.1\r\nHost: x\r\n" + strings.Repeat("X-Pad: "+clientPlanted+"\r\n", 300) + "\r\n"
			for name, raw := range map[string]string{
				"a header line with no colon": "GET /redfish/v1/ HTTP/1.1\r\nHost: x\r\n" + clientPlanted + "\r\n\r\n",
				"a line over 64 KiB": "GET /redfish/v1/ HTTP/1.1\r\nHost: x\r\nX-Pad: " + clientPlanted +
					strings.Repeat("x", 70<<10) + "\r\n\r\n",
				"more than 256 headers": many,
				"a bare LF":             "GET /" + clientPlanted + " HTTP/1.1\nHost: x\n\n",
				"a control byte":        "GET /" + clientPlanted + "\x01 HTTP/1.1\r\nHost: x\r\n\r\n",
				"two Content-Lengths": "POST /redfish/v1/ HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\nContent-Length: 3\r\n\r\n" +
					clientPlanted,
				"no protocol": "GET /" + clientPlanted + "\r\nHost: x\r\n\r\n",
				"a chunked body": "POST /te HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n5\r\n" + clientPlanted[:5] +
					"\r\n0\r\n\r\n",
				"a length and a coding": "POST /clte HTTP/1.1\r\nHost: x\r\nContent-Length: 4\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"0\r\n\r\n",
				"a request pipelined after a refused one": "POST /te2 HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n" +
					"0\r\n\r\nGET /redfish/v1/after HTTP/1.1\r\nHost: x\r\n\r\n",
				"two Host headers": "GET /duphost HTTP/1.1\r\nHost: x\r\nHost: x\r\n\r\n",
				"no Host":          "GET /nohost HTTP/1.1\r\nX: " + clientPlanted + "\r\n\r\n",
			} {
				got, _ := r.exchange(raw)
				if !bytes.HasPrefix(got, []byte("HTTP/1.1 400 ")) {
					t.Errorf("%s: answered %q, want a 400", name, got)
				}
				if bytes.Contains(got, []byte(clientPlanted)) {
					t.Errorf("%s: the answer quotes the request", name)
				}
			}
			if events := r.bmc.Events(); len(events) != 0 {
				t.Errorf("the refused requests opened %d upstream connections", len(events))
			}
			answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
			verdict(t, stubbmc.Exactly(r.bmc.Log(), []stubbmc.Req{{Method: "GET", Target: "/redfish/v1/"}}))
			tr, e := r.stop()
			for _, c := range []struct{ method, path string }{{"POST", "/te"}, {"POST", "/clte"}, {"POST", "/te2"},
				{"GET", "/duphost"}, {"GET", "/nohost"}} {
				if l := lineFor(t, tr, c.method, c.path); l.Status != (trace.Status{Failure: trace.RefusedRequest}) {
					t.Errorf("%s %s recorded %+v, want %s", c.method, c.path, l.Status, trace.RefusedRequest)
				}
			}
			for _, l := range tr.Lines {
				if string(l.RawPath) == "/redfish/v1/after" {
					t.Error("the request pipelined after a refusal was taken")
				}
			}
			if e.err != nil && strings.Contains(e.err.Error(), clientPlanted) {
				t.Errorf("the run's error quotes a request: %v", e.err)
			}
		})
	})
	t.Run("T-REC-002", func(t *testing.T) {
		notModified := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Cond",
			Headers: []wire.Header{{Name: "If-None-Match", Value: `"7"`}}},
			// A 304 may carry the length of the body it does not send; waiting for those bytes would hang.
			Respond: stubbmc.Respond{Status: 304, Reason: "Not Modified", Headers: []wire.Header{{Name: "ETag", Value: `"7"`},
				{Name: "Content-Length", Value: "412"}}}}
		sc := func() *stubbmc.Script {
			return script(
				answer("GET", "/redfish/v1/Html", 500, "<html><body>Internal error</body></html>",
					wire.Header{Name: "Content-Type", Value: "text/html"}),
				answer("GET", "/redfish/v1/Text", 404, "not here\n", wire.Header{Name: "Content-Type", Value: "text/plain"}),
				answer("GET", "/redfish/v1/Empty", 401, "", wire.Header{Name: "WWW-Authenticate", Value: `Basic realm="bmc"`}),
				notModified,
				answer("GET", "/redfish/v1/Busy", 503, `{"error":{"code":"Base.1.0.ServiceTemporarilyUnavailable"}}`,
					wire.Header{Name: "Retry-After", Value: "30"}, wire.Header{Name: "Content-Type", Value: "application/json"}))
		}
		t.Run("error bodies of every kind, a 304 and a 503 with Retry-After pass through unchanged", func(t *testing.T) {
			p := newPair(t, sc, nil)
			for _, raw := range []func(string) string{
				func(h string) string { return get("/redfish/v1/Html", h) },
				func(h string) string { return get("/redfish/v1/Text", h) },
				func(h string) string { return get("/redfish/v1/Empty", h) },
				func(h string) string { return get("/redfish/v1/Cond", h, `If-None-Match: "7"`) },
				func(h string) string { return get("/redfish/v1/Busy", h) },
			} {
				d, got := p.both(raw)
				if !bytes.Equal(got, d) {
					t.Errorf("through the proxy:\n%q\nwant\n%q", got, d)
				}
			}
			p.sameArrivals()
			p.finish()
		})
		t.Run("any status from 100 to 999, and a chunked answer with odd sizes, an extension and a trailer", func(t *testing.T) {
			odd := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Odd"},
				Respond: stubbmc.Respond{Status: 799, Reason: "Vendor",
					Headers: []wire.Header{{Name: "Content-Length", Value: "2"}},
					Body:    []byte("{}")}}
			chunked := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Chunked"},
				Raw: &stubbmc.Raw{Bytes: []byte(chunkedAnswer), End: stubbmc.RawClose}}
			p := newPair(t, func() *stubbmc.Script { return script(odd, chunked) }, nil)
			for _, path := range []string{"/redfish/v1/Odd", "/redfish/v1/Chunked"} {
				if d, got := p.both(func(h string) string { return get(path, h) }); !bytes.Equal(got, d) {
					t.Errorf("GET %s through the proxy:\n%q\nwant\n%q", path, got, d)
				}
			}
			tr := p.finish()
			wantStatus(t, tr, "GET", "/redfish/v1/Odd", trace.Status{Code: 799})
		})
	})
	t.Run("T-REC-003", func(t *testing.T) {
		const action = "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate"
		const monitor = "/redfish/v1/TaskService/TaskMonitors/7"
		sc := func() *stubbmc.Script {
			return script(
				answer("POST", action, 202, "", wire.Header{Name: "Location", Value: monitor}),
				nth(answer("GET", monitor, 202, "", wire.Header{Name: "Retry-After", Value: "1"}), 1),
				nth(answer("GET", monitor, 202, `{"TaskState":"Running"}`), 2),
				nth(answer("GET", monitor, 200, `{"TaskState":"Completed"}`), 3))
		}
		steps := []func(string) string{
			func(h string) string {
				return request("POST", action, h, `{"ImageURI":"https://fw.example/x.bin"}`, "Content-Type: application/json")
			},
			func(h string) string { return get(monitor, h) },
			func(h string) string { return get(monitor, h) },
			func(h string) string { return get(monitor, h) },
		}
		t.Run("the action and every poll pass through, the client seeing the stub's sequence", func(t *testing.T) {
			p := newPair(t, sc, nil)
			for i, raw := range steps {
				d, got := p.both(raw)
				if !bytes.Equal(got, d) {
					t.Errorf("step %d through the proxy:\n%q\nwant\n%q", i+1, got, d)
				}
			}
			p.sameArrivals()
			p.finish()
		})
		t.Run("a poll after the task is done reaches the stub, never a kept answer", func(t *testing.T) {
			r := newRig(t, sc(), nil)
			for _, raw := range steps {
				if _, err := r.exchange(raw(r.run.Addr())); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.exchange(get(monitor, r.run.Addr()))
			if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 404 ")) {
				t.Errorf("a fourth poll: %q (%v), want the stub's 404", got, err)
			}
			if n := len(r.bmc.Log()); n != 5 {
				t.Errorf("the stub logged %d requests, want 5", n)
			}
			r.finish()
		})
	})
	t.Run("T-REC-004", func(t *testing.T) {
		sc := func() *stubbmc.Script {
			return script(
				answer("GET", "/redfish/v1/Old301", 301, "",
					wire.Header{Name: "Location", Value: "https://bmc.example/redfish/v1/"}),
				answer("GET", "/redfish/v1/Old302", 302, "",
					wire.Header{Name: "Location", Value: "https://bmc.example:8443/redfish/v1/Systems?$top=1"}),
				answer("GET", "/redfish/v1/Old307", 307, "moved",
					wire.Header{Name: "location", Value: "https://192.0.2.7/redfish/v1/Chassis"}),
				answer("GET", "/redfish/v1/OldPath", 302, "", wire.Header{Name: "Location", Value: "/redfish/v1/Managers"}))
		}
		t.Run("an absolute redirect comes back on the proxy's authority, and the follow-up goes through it", func(t *testing.T) {
			p := newPair(t, sc, nil)
			for _, c := range []struct{ path, authority, follow string }{
				{"/redfish/v1/Old301", "bmc.example", "/redfish/v1/"},
				{"/redfish/v1/Old302", "bmc.example:8443", "/redfish/v1/Systems?$top=1"},
				{"/redfish/v1/Old307", "192.0.2.7", "/redfish/v1/Chassis"},
			} {
				d, got := p.both(func(h string) string { return get(c.path, h) })
				want := bytes.Replace(d, []byte("https://"+c.authority+"/"), []byte("https://"+p.run.Addr()+"/"), 1)
				if !bytes.Equal(got, want) {
					t.Errorf("GET %s through the proxy:\n%q\nwant\n%q", c.path, got, want)
					continue
				}
				head, _, _ := strings.Cut(string(got), "\r\n\r\n")
				var loc string
				for _, l := range strings.Split(head, "\r\n") {
					if name, value, ok := strings.Cut(l, ": "); ok && strings.EqualFold(name, "Location") {
						loc = value
					}
				}
				u, err := url.Parse(loc)
				if err != nil || u.Host != p.run.Addr() {
					t.Fatalf("the redirect points at %q", loc)
				}
				got, err = p.exchange(get(u.RequestURI(), u.Host))
				if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
					t.Errorf("the follow-up of %s: %q (%v)", c.path, got, err)
				}
				log := p.bmc.Log()
				if last := log[len(log)-1]; last.Target != c.follow {
					t.Errorf("the follow-up reached the stub as %s, want %s", last.Target, c.follow)
				}
			}
			p.finish()
		})
		t.Run("a redirect to a path is returned untouched", func(t *testing.T) {
			p := newPair(t, sc, nil)
			if d, got := p.both(func(h string) string { return get("/redfish/v1/OldPath", h) }); !bytes.Equal(got, d) {
				t.Errorf("through the proxy:\n%q\nwant\n%q", got, d)
			}
			p.finish()
		})
	})
	t.Run("T-REC-005", func(t *testing.T) {
		const sse = "/redfish/v1/EventService/SSE"
		const every = 10 * time.Second
		event := "id: 1\ndata: {\"EventType\":\"Alert\",\"Message\":\"" + strings.Repeat("x", 100) + "\"}\n\n"
		stream := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: sse}, Respond: stubbmc.Respond{Status: 200, Reason: "OK",
			Headers: []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}}, Body: []byte(event), Repeat: every}}
		var head bytes.Buffer
		testkit.Must(t, wire.WriteHead(&head, &wire.Response{Status: 200, Reason: "OK", Headers: stream.Respond.Headers}))
		// open sends the request and reads the stream as it comes, reporting what has arrived after each read.
		open := func(r *rig) (*bytesSeen, func()) {
			c := r.sent(get(sse, r.run.Addr()))
			seen := reading(c)
			return seen, func() { c.Close() }
		}
		t.Run("each event reaches the client when the stub emits it, past the cap on what is stored", func(t *testing.T) {
			r := newRig(t, script(stream), func(p *record.Proxy) { p.Limits.Body = int64(len(event)) })
			seen, _ := open(r)
			for k := 1; k <= 3; k++ {
				want := head.String() + strings.Repeat(event, k)
				seen.until(t, len(want))
				r.bmc.held(t, every)
				if n := r.clk.Waiters(); n != 1 {
					t.Fatalf("%d timers wait on the clock, want the stub's one: the proxy keeps none of its own", n)
				}
				if got := seen.bytes(); string(got) != want {
					t.Fatalf("after event %d the client holds\n%q\nwant\n%q", k, got, want)
				}
				r.clk.Advance(every)
			}
			tr, _ := r.stop()
			l := lineFor(t, tr, "GET", sse)
			b := l.RespBody
			if l.Status != (trace.Status{Code: 200}) || b == nil || b.Stored != int64(len(event)) || !b.Truncated ||
				b.Len < 3*int64(len(event)) {
				t.Errorf("the stream recorded as %+v, %+v", l.Status, l.RespBody)
			}
		})
		t.Run("a client that hangs up mid-stream has the upstream closed with no time passing", func(t *testing.T) {
			r := newRig(t, script(stream), nil)
			seen, hangUp := open(r)
			seen.until(t, head.Len()+len(event))
			r.bmc.held(t, every)
			at := r.clk.Now()
			hangUp()
			conn := r.bmc.Log()[0].ConnID
			r.bmc.connClosed(t, conn)
			if !r.clk.Now().Equal(at) {
				t.Errorf("the clock moved")
			}
			tr, _ := r.stop()
			wantStatus(t, tr, "GET", sse, trace.Status{Code: 200})
		})
	})
	t.Run("T-REC-006", func(t *testing.T) {
		const upload = "/redfish/v1/UpdateService/upload"
		sc := func() *stubbmc.Script {
			return script(answer("POST", upload, 202, "",
				wire.Header{Name: "Location", Value: "/redfish/v1/TaskService/TaskMonitors/1"}))
		}
		t.Run("an upload larger than the proxy holds streams: the stub has bytes before the client sent all", func(t *testing.T) {
			r := newRig(t, sc(), nil)
			body, contentType, _ := multipart(32<<20, "FIRMWARE-STREAMED")
			c := r.dial()
			head := "POST " + upload + " HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Type: " + contentType +
				"\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n"
			first := 1 << 20
			send(t, c, head+string(body[:first]))
			r.bmc.waitLog(t, "upload bytes at the stub", func(log []stubbmc.Entry) bool {
				return len(log) == 1 && log[0].BodyLen > 0
			})
			got, err := talk(t, c, string(body[first:]))
			if err != nil || !bytes.HasPrefix(got, []byte("HTTP/1.1 202 ")) {
				t.Fatalf("the upload's answer: %q (%v)", got, err)
			}
			e := r.bmc.Log()[0]
			if e.BodyLen != len(body) || e.BodySHA256 != sum(body) {
				t.Errorf("the stub got %d bytes hashing %s, want %d hashing %s", e.BodyLen, e.BodySHA256, len(body), sum(body))
			}
			r.finish()
		})
		t.Run("an upload that waits for 100 Continue gets it from the stub and is byte for byte direct", func(t *testing.T) {
			p := newPair(t, sc, nil)
			body := strings.Repeat("u", 64<<10)
			send := func(c net.Conn, host string) []byte {
				bounded(t, c)
				head := "POST " + upload + " HTTP/1.1\r\nHost: " + host + "\r\nExpect: 100-continue\r\nContent-Length: " +
					strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n"
				send(t, c, head)
				interim := make([]byte, len("HTTP/1.1 100 Continue\r\n\r\n"))
				if _, err := io.ReadFull(c, interim); err != nil {
					t.Fatalf("waiting for 100 Continue: %v", err)
				}
				rest, err := talk(t, c, body)
				testkit.Must(t, err)
				return append(interim, rest...)
			}
			dc, err := tls.Dial("tcp", p.direct.Addr(), &tls.Config{InsecureSkipVerify: true})
			testkit.Must(t, err)
			defer dc.Close()
			want, got := send(dc, p.direct.Addr()), send(p.dial(), p.run.Addr())
			if !bytes.Equal(got, want) {
				t.Errorf("through the proxy:\n%q\nwant\n%q", got, want)
			}
			p.sameArrivals()
			tr := p.finish()
			if l := lineFor(t, tr, "POST", upload); len(l.Interim) != 1 || l.Interim[0].Status != 100 {
				t.Errorf("the interim answers recorded as %+v", l.Interim)
			}
		})
		t.Run("a large upload and a large answer pass through a proxy whose memory stays bounded", func(t *testing.T) {
			endless := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Endless"}, Raw: &stubbmc.Raw{
				Bytes: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\n\r\n" + strings.Repeat("e", 64<<10)),
				End:   stubbmc.RawEndless}}
			b := serveStub(t, script(endless, sc().Rules[0]), clock.NewDriven(epoch))
			ch := startChild(t, "https://"+b.Addr())
			const size = 512 << 20
			// A client that never reads an endless answer: the proxy must hold back, not buffer it.
			stalled := ch.dial(t)
			send(t, stalled, get("/redfish/v1/Endless", ch.addr))
			reader := ch.dial(t)
			send(t, reader, get("/redfish/v1/Endless", ch.addr))
			if n, err := io.CopyN(io.Discard, reader, size); err != nil || n != size {
				t.Fatalf("read %d of the answer: %v", n, err)
			}
			reader.Close()
			up := ch.dial(t)
			if _, err := io.WriteString(up, "POST "+upload+" HTTP/1.1\r\nHost: "+ch.addr+
				"\r\nContent-Type: application/octet-stream"+
				"\r\nContent-Length: "+strconv.Itoa(size)+"\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			piece := bytes.Repeat([]byte("p"), 1<<20)
			for range size >> 20 {
				if _, err := up.Write(piece); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := io.ReadAll(up); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) || !bytes.HasPrefix(got,
				[]byte("HTTP/1.1 202 ")) {
				t.Fatalf("the upload's answer: %q (%v)", got, err)
			}
			if peak := ch.memory(t); peak > 256<<20 {
				t.Errorf("the proxy took %d MiB from the system relaying %d MiB each way", peak>>20, size>>20)
			}
		})
		t.Run("a client that hangs up mid-upload has the upstream closed, the upload never completed", func(t *testing.T) {
			r := newRig(t, sc(), nil)
			body, contentType, _ := multipart(4<<20, "FIRMWARE-CUT")
			c := r.dial()
			head := "POST " + upload + " HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Type: " + contentType +
				"\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
			send(t, c, head+string(body[:1<<20]))
			r.bmc.waitLog(t, "upload bytes at the stub", func(log []stubbmc.Entry) bool {
				return len(log) == 1 && log[0].BodyLen > 0
			})
			c.Close()
			conn := r.bmc.Log()[0].ConnID
			r.bmc.connClosed(t, conn)
			log := r.bmc.Log()
			if len(log) != 1 || log[0].BodyLen >= len(body) {
				t.Errorf("the stub logged %d requests, the upload with %d of %d bytes", len(log), log[0].BodyLen, len(body))
			}
			r.stop()
		})
	})
	t.Run("T-REC-008", func(t *testing.T) {
		t.Run("after the idle hour a client's request is all the stub receives", func(t *testing.T) {
			r := newRig(t, script(), nil)
			for range 60 {
				r.clk.Advance(time.Minute)
			}
			answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
			verdict(t, stubbmc.Exactly(r.bmc.Log(), []stubbmc.Req{{Method: "GET", Target: "/redfish/v1/"}}))
			opened := 0
			for _, e := range r.bmc.Events() {
				if e.Kind == stubbmc.EventOpen {
					opened++
				}
			}
			if opened != 1 {
				t.Errorf("the stub saw %d connections, want 1", opened)
			}
			r.finish()
		})
	})
}

// multipart is a firmware upload of about n bytes: an UpdateParameters part, then a file part, returned
// too, whose bytes begin with mark.
func multipart(n int, mark string) (body []byte, contentType string, file []byte) {
	const boundary = "tyto-boundary-0001"
	var b bytes.Buffer
	b.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"UpdateParameters\"\r\n" +
		"Content-Type: application/json\r\n\r\n{\"Targets\":[]}\r\n")
	b.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"UpdateFile\"; filename=\"fw.bin\"\r\n" +
		"Content-Type: application/octet-stream\r\n\r\n")
	start := b.Len()
	b.WriteString(mark)
	for i := 0; b.Len() < n; i++ {
		b.WriteByte(byte(i * 7))
	}
	file = bytes.Clone(b.Bytes()[start:])
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes(), "multipart/form-data; boundary=" + boundary, file
}

// chunkedAnswer is chunked with odd sizes, a chunk extension and a trailer: the proxy must pass its framing
// on as sent, and store the payload it carries.
const chunkedAnswer = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Type: application/json\r\n\r\n" +
	"7;ext=1\r\n{\"a\":1}\r\n3\r\n,\"b\r\n00a \r\n\":\"xyzwv\"}\r\n0\r\nX-Trailer: t\r\n\r\n"

// chunkedPayload is what chunkedAnswer carries.
const chunkedPayload = `{"a":1},"b":"xyzwv"}`
