// SPDX-License-Identifier: BSD-3-Clause

package testkit

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestUnstarted(t *testing.T) {
	t.Run("a TLS server on its own loopback address is verified by its client", func(t *testing.T) {
		srv := Unstarted(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
		srv.StartTLS()
		defer srv.Close()
		if a := netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr(); !a.IsLoopback() {
			t.Errorf("listening on %s, want a loopback address", a)
		}
		resp, err := srv.Client().Get(srv.URL)
		Must(t, err)
		resp.Body.Close()
		if resp.StatusCode != http.StatusTeapot {
			t.Errorf("status %d, want the handler's", resp.StatusCode)
		}
	})
}
