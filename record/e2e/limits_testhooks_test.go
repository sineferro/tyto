// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/hooks"
)

// limitTrace sets the limits a run's trace is held to, and returns what puts them back.
func limitTrace(_ testing.TB, lim trace.Limits) func() { return record.LimitTrace(lim) }

// limitConns sets how many client connections a run serves at once, and returns what puts it back.
func limitConns(_ testing.TB, n int) func() { return record.LimitConns(n) }

func TestStoredLimitWriterBehind(t *testing.T) {
	t.Run("a line stored within the trace's bytes is kept, though the writer comes to it once later bodies spent the rest",
		func(t *testing.T) {
			storedToLimit(t, func(t *testing.T) func() {
				_, release := stallWriter(t)
				return release
			})
		})
	t.Run("a line stored within the trace's bytes is kept, though its body reaches the disk once later bodies spent the rest",
		func(t *testing.T) {
			storedToLimit(t, func(t *testing.T) func() {
				gate := make(chan struct{})
				var once sync.Once
				var first atomic.Bool
				hooks.OnTraceWrite(func(file string, n int) (int, error) {
					if strings.HasPrefix(file, "bodies/") && first.CompareAndSwap(false, true) {
						<-gate
					}
					return n, nil
				})
				release := func() { once.Do(func() { close(gate) }) }
				t.Cleanup(func() {
					release()
					hooks.OnTraceWrite(nil)
				})
				return release
			})
		})
}

func TestUploadLineAtLimit(t *testing.T) {
	t.Run("an upload's line stored within the trace's bytes is kept, though its part reaches the disk once later bodies "+
		"spent the rest", func(t *testing.T) {
		const most = 64 << 10
		const multi = "/redfish/v1/UpdateService/upload"
		defer limitTrace(t, trace.Limits{Lines: 1 << 20, Bytes: most, Cost: 1 << 30})()
		update := `{"@odata.id":"/redfish/v1/UpdateService","MultipartHttpPushUri":"` + multi + `"}`
		r := newRig(t, script(answer("GET", "/redfish/v1/UpdateService", 200, update,
			wire.Header{Name: "Content-Type", Value: "application/json"}),
			answer("POST", multi, 202, ""),
			answer("GET", "/redfish/v1/", 200, `{"a":"`+strings.Repeat("plain words ", 1<<10)+`"}`)), nil)
		gate := make(chan struct{})
		var once sync.Once
		hooks.OnTraceWrite(func(file string, n int) (int, error) {
			if strings.Contains(file, ".req.") {
				<-gate
			}
			return n, nil
		})
		release := func() { once.Do(func() { close(gate) }) }
		t.Cleanup(func() {
			release()
			hooks.OnTraceWrite(nil)
		})
		host := r.run.Addr()
		okExchange(t, r, get("/redfish/v1/UpdateService", host))
		mp, mpType, _ := multipart(8<<10, "FIRMWARE-UPLOADED")
		okExchange(t, r, request("POST", multi, host, string(mp), "Content-Type: "+mpType))
		for range 10 {
			okExchange(t, r, get("/redfish/v1/", host))
		}
		release()
		tr, _ := r.stop()
		if l := lineFor(t, tr, "POST", multi); l.ReqBody == nil || len(l.ReqBody.Parts) != 2 ||
			l.ReqBody.Parts[0].File == "" {
			t.Errorf("the upload recorded as %+v, want its two parts, the first stored", l.ReqBody)
		}
		heldTo(t, r.out, most)
	})
}
