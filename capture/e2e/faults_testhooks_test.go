// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/hooks"
)

func TestFaults(t *testing.T) {
	const a, bb = "/redfish/v1/A", "/redfish/v1/B"
	tree := func(t *testing.T) (*bmc, *capture.Run) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)))
		r, _ := newRun(t, b)
		return b, r
	}
	for _, c := range []struct {
		name, fault string
		arm         func()
	}{
		{"a panic in the crawl still logs out, and goes on", "crawl fault", func() {
			hooks.OnCaptureSend(func(m, tg string) (string, string) {
				if tg == bb {
					panic("crawl fault")
				}
				return m, tg
			})
		}},
		{"a panic after the logout logs out no second time", "link fault", func() {
			hooks.OnCaptureLink(func(capdir.Link) error { panic("link fault") })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.arm()
			t.Cleanup(func() { hooks.OnCaptureSend(nil); hooks.OnCaptureLink(nil) })
			b, r := tree(t)
			func() {
				defer func() {
					if p := recover(); p != c.fault {
						t.Errorf("Do recovered %v, want the panic to go on", p)
					}
				}()
				_, _ = r.Do(t.Context())
			}()
			lastIs(t, b, "DELETE", session1)
			if n := count(b.Log(), "DELETE", session1); n != 1 {
				t.Errorf("the session was deleted %d times, want once", n)
			}
			if l := readOut(t, r.Out).Requests; l[len(l)-1].Method != "DELETE" || l[len(l)-2].Method == "DELETE" {
				t.Errorf("requests.jsonl ends %+v; want one logout line", l[len(l)-2:])
			}
		})
	}

	t.Run("a panic in the logout's own line logs out no second time", func(t *testing.T) {
		b, r := tree(t)
		fired := false
		hooks.OnCaptureKill(func(event string, _ int) {
			if log := b.Log(); event == "line" && !fired && log[len(log)-1].Method == "DELETE" {
				fired = true
				panic("logout fault")
			}
		})
		t.Cleanup(func() { hooks.OnCaptureKill(nil) })
		func() {
			defer func() {
				if p := recover(); p != "logout fault" {
					t.Errorf("Do recovered %v, want the panic to go on", p)
				}
			}()
			_, _ = r.Do(t.Context())
		}()
		if !fired {
			t.Fatal("the hook never met the logout")
		}
		if n := count(b.Log(), "DELETE", session1); n != 1 {
			t.Errorf("the session was deleted %d times, want once", n)
		}
	})

	t.Run("the links stop at the first that fails to write, leaving no gap", func(t *testing.T) {
		hooks.OnCaptureLink(func(l capdir.Link) error {
			if l.Raw == a {
				return errors.New("link fault")
			}
			return nil
		})
		t.Cleanup(func() { hooks.OnCaptureLink(nil) })
		_, r := tree(t)
		ended(t, complete(t, r), r.Out.Path, 10, "write-error")
		linksAre(t, readOut(t, r.Out), linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""))
	})
}
