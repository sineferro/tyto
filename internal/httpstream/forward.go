// SPDX-License-Identifier: BSD-3-Clause

package httpstream

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// headerTime is how long a service may take to begin its answer.
const headerTime = 30 * time.Second

// Forward is a handler that asks each request of the HTTP service at addr of the network, "unix" or "tcp". A guest gets a 502
// where the service cannot be reached or does not answer in time.
func Forward(network, addr string) http.Handler {
	silent := log.New(io.Discard, "", 0)
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: "service"}) // which the dial does not look at
			r.Out.Host = r.In.Host
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: headerTime}).DialContext(ctx, network, addr)
			},
			DisableKeepAlives:     true,
			DisableCompression:    true,
			ResponseHeaderTimeout: headerTime,
		},
		ErrorLog: silent,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "the service does not answer", http.StatusBadGateway)
		},
	}
}
