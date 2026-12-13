// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// atRoleRequest holds the role read as it is about to ask for path, reporting it, until release is closed; with
// ended set it then waits, before letting the read look, until the connection the read keeps has ended or spoken.
func atRoleRequest(t *testing.T, path string, ended bool) (entered chan struct{}, release chan struct{}) {
	t.Helper()
	entered, release = make(chan struct{}, 1), make(chan struct{})
	hooks.OnRecordRoleRequest(func(p string, poll func() (bool, <-chan struct{})) {
		if p != path {
			return
		}
		entered <- struct{}{}
		<-release
		for ended && poll != nil {
			ready, changed := poll()
			if ready {
				return
			}
			select {
			case <-changed:
			case <-time.After(failsafe):
				return
			}
		}
	})
	t.Cleanup(func() { hooks.OnRecordRoleRequest(nil) })
	return entered, release
}

// rawCollection answers the Accounts collection byte for byte and closes the connection with no word of it.
func rawCollection(members ...string) stubbmc.Rule {
	body := `{"Members":[`
	for i, m := range members {
		if i > 0 {
			body += ","
		}
		body += `{"@odata.id":"` + m + `"}`
	}
	body += `]}`
	return stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: accountsPath}, Raw: &stubbmc.Raw{
		Bytes: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) +
			"\r\n\r\n" + body), End: stubbmc.RawClose}}
}

func TestRoleReadConnection(t *testing.T) {
	t.Run("a BMC that closed the read's connection without a word between answers is dialled again", func(t *testing.T) {
		entered, release := atRoleRequest(t, accountsPath+"/1", true)
		u := &upstreams{}
		r := newRig(t, authScript(rawCollection(accountsPath+"/1"), account(accountsPath+"/1", acctUser, acctRole)),
			func(p *record.Proxy) { p.Dial = u.dial })
		answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
		await(t, entered, "the member's read about to be sent")
		close(release)
		r.bmc.readEnded(t, accountsPath+"/1")
		tr := r.finish()
		if dials, _ := u.counts(); tr.Role != acctRole || dials != 3 {
			t.Errorf("role %q, %d dials; want %s, and the client's and two of the read's", tr.Role, dials, acctRole)
		}
	})
	t.Run("a read whose BMC closed between answers is not dialled again once the run stops", func(t *testing.T) {
		entered, release := atRoleRequest(t, accountsPath+"/1", false)
		u := &upstreams{}
		r := newRig(t, authScript(closing(accounts(accountsPath+"/1")), account(accountsPath+"/1", acctUser, acctRole)),
			func(p *record.Proxy) { p.Dial = u.dial })
		answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
		await(t, entered, "the member's read about to be sent")
		r.cancel()
		refusesNew(t, r.run.Addr())
		close(release)
		tr, e := r.runEnded()
		if dials, _ := u.counts(); dials != 2 || len(proxyLines(tr)) != 1 || e.code != 0 {
			t.Errorf("%d dials, %d lines of the proxy's, exit %d; want the client's and the collection's, its line "+
				"alone, and 0", dials, len(proxyLines(tr)), e.code)
		}
	})
}

// named are the sidecars the trace's lines name.
func named(tr *trace.Trace) map[string]bool {
	out := map[string]bool{}
	for _, l := range tr.Lines {
		for _, b := range []*trace.Body{l.ReqBody, l.RespBody} {
			if b == nil {
				continue
			}
			if b.File != "" {
				out[b.File] = true
			}
			for _, p := range b.Parts {
				if p.File != "" {
					out[p.File] = true
				}
			}
		}
	}
	return out
}

func TestRoleReadCut(t *testing.T) {
	t.Run("a collection answer cut mid-body is recorded reset with its sidecar named; no sidecar is left unnamed",
		func(t *testing.T) {
			var calls atomic.Int64
			_, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) {
				if calls.Add(1) == 1 {
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
				} else {
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n"+
						`{"Members":[`)
				}
				c.Close()
			})
			flushed := onFlush(t)
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			// The role read's line, after the client's, so the stop cannot cut the read.
			for seq := flushed.next(t); seq != 2; seq = flushed.next(t) {
				t.Logf("flushed %d", seq)
			}
			tr := r.finish()
			own := proxyLines(tr)
			if len(own) != 1 || own[0].Status != (trace.Status{Failure: trace.Reset}) || own[0].RespBody == nil ||
				own[0].RespBody.File == "" {
				t.Fatalf("the proxy's lines %+v, want the collection's reset with its sidecar", own)
			}
			names := named(tr)
			es, err := os.ReadDir(filepath.Join(r.out, "bodies"))
			testkit.Must(t, err)
			for _, e := range es {
				if !names["bodies/"+e.Name()] {
					t.Errorf("the sidecar %s is named by no line", e.Name())
				}
			}
		})
}

func TestRoleReadOrder(t *testing.T) {
	t.Run("the role read's lines follow the line of the answer that started it", func(t *testing.T) {
		// The client's GET is seq 1, and the role read's collection and member 2 and 3.
		const member = 3
		written := make(chan struct{})
		hooks.OnRecordWrite(func(seq int) {
			if seq == member {
				close(written)
			}
		})
		t.Cleanup(func() { hooks.OnRecordWrite(nil) })
		// Held until the role read is on the disk, the request's line comes after it unless its place came first.
		hooks.OnRecordRoleStart(func() {
			select {
			case <-written:
			case <-time.After(failsafe):
				t.Error("the role read's member line was never written")
			}
		})
		t.Cleanup(func() { hooks.OnRecordRoleStart(nil) })
		r := newRig(t, authScript(accounts(accountsPath+"/1"), account(accountsPath+"/1", acctUser, acctRole)), nil)
		answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
		tr := r.finish()
		var seqs []int
		for _, l := range tr.Lines {
			seqs = append(seqs, l.Seq)
		}
		if !slices.Equal(seqs, []int{1, 2, member}) || tr.Role != acctRole {
			t.Errorf("lines %v, role %q; want [1 2 %d], %s", seqs, tr.Role, member, acctRole)
		}
	})
}
