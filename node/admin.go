// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// readGuard is how long a whole request, a restore's body included, may take to arrive.
const readGuard = time.Minute

// maxAdmin is the most connections the operator listener holds at once; the next waits to be accepted.
const maxAdmin = 64

// adminServer serves h on the operator listener. Its timeouts are socket guards on wall time, not logic: the node
// clock may stand still. A whole request, a restore's body included, must arrive within the read guard.
func adminServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: readGuard,
		IdleTimeout: 30 * time.Second, DisableGeneralOptionsHandler: true}
}

func capped(ln net.Listener, n int) net.Listener {
	return &cappedListener{Listener: ln, tokens: make(chan struct{}, n)}
}

type cappedListener struct {
	net.Listener
	tokens chan struct{}
}

func (l *cappedListener) Accept() (net.Conn, error) {
	l.tokens <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.tokens
		return nil, err
	}
	return &cappedConn{Conn: c, release: sync.OnceFunc(func() { <-l.tokens })}, nil
}

type cappedConn struct {
	net.Conn
	release func()
}

func (c *cappedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}
