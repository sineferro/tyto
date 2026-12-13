// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// stamps reports each time the proxy reads the clock for a request's timing.
type stamps struct{ ch chan string }

func onStamp(t *testing.T) *stamps {
	t.Helper()
	s := &stamps{ch: make(chan string, 64)}
	hooks.OnRecordStamp(func(_ int, stamp string) { s.ch <- stamp })
	t.Cleanup(func() { hooks.OnRecordStamp(nil) })
	return s
}

// await waits for the proxy to take the stamp named, failing on any other first.
func (s *stamps) await(t *testing.T, stamp string) {
	t.Helper()
	select {
	case got := <-s.ch:
		if got != stamp {
			t.Fatalf("the proxy stamped %q, want %q", got, stamp)
		}
	case <-time.After(failsafe):
		t.Fatalf("the proxy never stamped %q", stamp)
	}
}

// The line cases read the clock's effect on the proxy's own stamps, so they wait on the stamp hook and run with
// testhooks alone.
func TestRecordLines(t *testing.T) {
	t.Run("T-REC-020", func(t *testing.T) {
		t.Run("a walk is one line per request, with every field, seq contiguous and t an offset", func(t *testing.T) {
			r := newRig(t, script(), nil)
			queue, seen := []string{"/redfish/v1/"}, map[string]bool{"/redfish/v1/": true}
			var walked []string
			for len(queue) > 0 && len(walked) < 15 {
				target := queue[0]
				queue = queue[1:]
				got := okExchange(t, r, get(target, r.run.Addr()))
				walked = append(walked, target)
				for _, l := range links(got) {
					if !seen[l] {
						seen[l] = true
						queue = append(queue, l)
					}
				}
				r.clk.Advance(250 * time.Millisecond)
			}
			tr := r.finish()
			if len(tr.Lines) != len(walked) {
				t.Fatalf("%d lines for %d requests", len(tr.Lines), len(walked))
			}
			for i, l := range tr.Lines {
				if l.Seq != i+1 || l.T != float64(i)*0.25 || l.Label != label || l.Conn < 1 || string(l.Method) != "GET" ||
					string(l.RawPath) != walked[i] || l.Status != (trace.Status{Code: 200}) || l.RespBody == nil ||
					l.ReqBody != nil || l.Auth != "none" {
					t.Errorf("line %d: %+v", i+1, l)
				}
			}
			for i, m := range rawLines(t, r.out) {
				for _, k := range lineKeys {
					if _, ok := m[k]; !ok {
						t.Errorf("line %d has no %s", i+1, k)
					}
				}
			}
		})
		t.Run("sizes and timings are the upstream's, and absolute links are counted across reads", func(t *testing.T) {
			body := `{"@odata.id":"https://bmc.example/redfish/v1/Timed","Links":[{"@odata.id":"https://bmc.example/a"},` +
				`{"@odata.id":"/redfish/v1/b"},{"@odata.id":"https://bmc.example/c"}]}`
			timed := answer("GET", "/redfish/v1/Timed", 200, body)
			timed.Respond.Delay = 2 * time.Second
			timed.Respond.Trickle = &stubbmc.Trickle{Bytes: 7, Every: time.Second}
			stamps := onStamp(t)
			r := newRig(t, script(timed, answer("POST", "/redfish/v1/Sized", 201, "created")), nil)
			c := r.sent(get("/redfish/v1/Timed", r.run.Addr()))
			seen := reading(c)
			// The clock moves only once the proxy has read it for the step before, so each stamp lands where it is due.
			r.bmc.held(t, timed.Respond.Delay)
			stamps.await(t, "sent")
			r.clk.Advance(timed.Respond.Delay)
			stamps.await(t, "first")
			pieces := (len(body) + 6) / 7
			for range pieces - 1 {
				r.bmc.held(t, time.Second)
				r.clk.Advance(time.Second)
			}
			var want bytes.Buffer
			if err := wire.WriteResponse(&want, &wire.Response{Status: 200, Reason: "OK", Headers: timed.Respond.Headers,
				Body: []byte(body)}); err != nil {
				t.Fatal(err)
			}
			seen.until(t, want.Len())
			if got := seen.bytes(); !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("the trickled answer: %q", got)
			}
			sent := strings.Repeat("s", 123)
			okExchange(t, r, request("POST", "/redfish/v1/Sized", r.run.Addr(), sent))
			tr := r.finish()
			l := lineFor(t, tr, "GET", "/redfish/v1/Timed")
			if l.TTFBMs != 2000 || l.DurMs != float64(2000+(pieces-1)*1000) || l.ProxyMs != 0 || l.ReqBytes != 0 ||
				l.RespBytes != int64(len(body)) || l.AbsIDs != 3 {
				t.Errorf("ttfb %v dur %v proxy %v req %d resp %d absIds %d; want 2000 %d 0 0 %d 3", l.TTFBMs, l.DurMs, l.ProxyMs,
					l.ReqBytes, l.RespBytes, l.AbsIDs, 2000+(pieces-1)*1000, len(body))
			}
			p := lineFor(t, tr, "POST", "/redfish/v1/Sized")
			if p.ReqBytes != 123 || p.RespBytes != int64(len("created")) || p.AbsIDs != 0 || p.TTFBMs != 0 || p.DurMs != 0 {
				t.Errorf("the POST: req %d resp %d absIds %d ttfb %v dur %v", p.ReqBytes, p.RespBytes, p.AbsIDs, p.TTFBMs,
					p.DurMs)
			}
		})
		t.Run("an answer held back a day has a day's time to first byte", func(t *testing.T) {
			day := answer("GET", "/redfish/v1/Day", 200, `{"day":1}`)
			day.Respond.Delay = 24 * time.Hour
			stamps := onStamp(t)
			r := newRig(t, script(day), nil)
			c := r.sent(get("/redfish/v1/Day", r.run.Addr()))
			r.bmc.held(t, day.Respond.Delay)
			stamps.await(t, "sent")
			r.clk.Advance(day.Respond.Delay)
			if got, err := talk(t, c, ""); err != nil || !bytes.HasSuffix(got, []byte(`{"day":1}`)) {
				t.Fatalf("the answer: %q (%v)", got, err)
			}
			tr := r.finish()
			if l := lineFor(t, tr, "GET", "/redfish/v1/Day"); l.TTFBMs != 24*3600*1000 || l.DurMs != 24*3600*1000 {
				t.Errorf("ttfb_ms %v dur_ms %v, want a day each", l.TTFBMs, l.DurMs)
			}
		})
		t.Run("a connection that sends no request adds no line", func(t *testing.T) {
			r := newRig(t, script(), nil)
			r.dial().Close()
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			tr := r.finish()
			if len(tr.Lines) != 1 || tr.Lines[0].Seq != 1 {
				t.Errorf("%d lines, want the one request's", len(tr.Lines))
			}
		})
	})
}
