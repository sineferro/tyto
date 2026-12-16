// SPDX-License-Identifier: BSD-3-Clause

package capture_test

import (
	"context"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// A signal leaves the run waiting on a logout the BMC never answers; a second one abandons it, and the run ends with
// the logout failed. The run's own goroutines, the abandon watcher among them, run here under the race detector.
func TestAbandonEndsAHungLogout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		epoch := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
		clk := clock.NewDriven(epoch) // never advanced, so nothing but the abandon ends the logout
		pipes := new(stubbmc.Pipes)
		b := stubbmc.New(&stubbmc.Script{Auth: &stubbmc.Auth{User: "admin", Password: "fake-pass"},
			Sessions: &stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: stubbmc.DeleteHang}},
			stubbmc.HoldClock{Clock: clk})
		if err := b.StartOn(pipes); err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		out, err := atrest.Open("", filepath.Join(t.TempDir(), "out"), "plat", epoch)
		if err != nil {
			t.Fatal(err)
		}
		abandon := make(chan struct{})
		r := &capture.Run{Target: &url.URL{Scheme: "https", Host: b.Addr()},
			Auth: capture.Auth{User: "admin", Password: "fake-pass"},
			Limits: capture.Limits{Timeout: time.Minute, Retries: 3, ErrorRun: 1001, MaxRequests: 1000, MaxRuntime: time.Hour,
				ReloginWindow: time.Minute, MaxBody: 1 << 20, LogPages: 2, LogEntries: 20, MaxMembers: 200, MaxLinks: 1000,
				MaxLinkBytes: 1 << 20, HealthFails: 3, MaxUnhealthy: time.Hour, ProbeTimeout: time.Minute},
			Clock: clk, Out: out, Dial: pipes.Dial, Platform: "plat", Role: "bmc", Abandon: abandon, Insecure: true,
			Resolver: &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("no name server in tests")
			}}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type result struct {
			sum capture.Summary
			err error
		}
		done := make(chan result, 1)
		go func() {
			sum, err := r.Do(ctx)
			done <- result{sum, err}
		}()
		deleted := func(log []stubbmc.Entry) bool {
			return slices.ContainsFunc(log, func(e stubbmc.Entry) bool { return e.Method == "DELETE" })
		}
		if err := b.WaitLog(deleted, time.Hour); err != nil {
			t.Fatalf("the run never logged out: %v", err)
		}
		cancel()
		synctest.Wait()
		select {
		case res := <-done:
			t.Fatalf("a signal ended the logout's wait: %+v, %v", res.sum, res.err)
		default:
		}
		close(abandon)
		synctest.Wait()
		select {
		case res := <-done:
			if res.err != nil || res.sum.Logout == nil {
				t.Errorf("the abandoned run ended with logout error %v, Do's error %v; want a logout error alone",
					res.sum.Logout, res.err)
			}
		default:
			t.Fatal("the abandon left the run waiting on its logout")
		}
	})
}
