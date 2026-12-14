// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

// surfacing is an edit giving the levels BMC's set at file the life of its Redfish surface, as a flow mapping.
func surfacing(file, life string) machines.Change {
	return machines.Replace(file, levelsReset, levelsReset+"  surface-life: {redfish: "+life+"}\n")
}

// surfaceRig is the levels machine, its BMC given the surface life at both its levels.
func surfaceRig(t *testing.T, life string) rig {
	t.Helper()
	return levelRig(t, "levels", surfacing(levelsL1, life), surfacing(levelsL2, life))
}

// surfaceRigs gives the levels machine with its BMC's surface given a life, built once for each life t asks for: building
// it costs far more than serving a node of it, and a node leaves it as it was.
func surfaceRigs(t *testing.T) func(life string) rig {
	t.Helper()
	built := map[string]rig{}
	return func(life string) rig {
		if _, ok := built[life]; !ok {
			built[life] = surfaceRig(t, life)
		}
		return built[life]
	}
}

// awaitSurface waits for the node's surface to be in want, and gives its status.
func awaitSurface(t *testing.T, n *Node, want surf.State) surf.Status {
	t.Helper()
	s := n.surfaceNow()
	for {
		changed := s.Changed()
		if st := s.Status(); st.State == want {
			return st
		}
		select {
		case <-changed:
		case <-time.After(surfaceWait):
			t.Fatalf("the surface is %s, never %s", s.Status().State, want)
		}
	}
}

func TestSurfaceCrashedServed(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("a crashed surface at the node", func(t *testing.T) {
		t.Run("a crashed surface refuses connections on its port, which none else takes, then serves it", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			addr := r.n.RedfishAddr().String()
			wantSet(t, r.n, "crashed", "")
			wantRefused(t, addr, "crashed")
			wantHeld(t, addr)
			wantSet(t, r.n, "up", "")
			if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Errorf("GET /redfish/v1 after the crash = %d, want 200", got.Status)
			}
			if got := r.n.RedfishAddr().String(); got != addr {
				t.Errorf("the node serves on %s after the crash, want the port it had, %s", got, addr)
			}
		})
		t.Run("a connection open when the surface crashes is reset", func(t *testing.T) {
			r := modelServed(t, rigs(plainLife))
			_, br := answered(t, r.n)
			wantSet(t, r.n, "crashed", "")
			_, err := br.Peek(1)
			wantReset(t, err, "an idle connection of a crashed surface")
		})
		t.Run("a node that cannot keep its port resets the connections it takes, and says so", func(t *testing.T) {
			was := listenShared
			listenShared = net.Listen // a socket that does not share its port leaves none to keep it with
			t.Cleanup(func() { listenShared = was })
			log := &guardedBuffer{}
			cfg := rigs(plainLife)
			cfg.Log = log
			r := modelServed(t, cfg)
			wantSet(t, r.n, "crashed", "")
			wantReset(t, <-startedTLS(t, r.n), "a connection made to a crashed surface that could not refuse it")
			if got := strings.Count(log.String(), "the Redfish port could not be kept"); got != 1 {
				t.Errorf("the log tells %d times of the port it could not keep, want once: %q", got, log.String())
			}
			wantSet(t, r.n, "up", "")
			if got := r.fetch(t, "GET", "/redfish/v1"); got.Status != 200 {
				t.Errorf("GET /redfish/v1 after the crash = %d, want 200", got.Status)
			}
		})
		for _, then := range []surf.State{surf.Up, surf.Stuck} {
			t.Run("a restart that cannot listen on its port again ends the service and is listed, set "+string(then),
				func(t *testing.T) {
					if runtime.GOOS != "linux" {
						t.Skip("a crashed surface lets go of its listener on Linux only")
					}
					var fail atomic.Bool
					was := listenShared
					listenShared = func(network, addr string) (net.Listener, error) {
						if fail.Load() {
							return nil, errors.New("no port")
						}
						return was(network, addr)
					}
					t.Cleanup(func() { listenShared = was })
					n, err := rigs(plainLife).New(t, clock.NewDriven(epoch))
					testkit.Must(t, err)
					served := make(chan error, 1)
					go func() { served <- n.Serve(context.Background()) }()
					t.Cleanup(n.Close)
					wantSet(t, n, "crashed", "")
					fail.Store(true)
					testkit.Must(t, n.surfaceNow().Set(then, 0)) // the service ends, and with it the operator's listener
					if err := nodetest.Within(t, served); !errors.Is(err, ErrListen) {
						t.Errorf("Serve = %v once the port could not be listened on again, want ErrListen", err)
					}
					f := n.Validity().Failures
					if len(f) != 1 || f[0].Kind != operator.KindListen || f[0].Unit != "redfish" || f[0].Marker != "listen-1" {
						t.Errorf("failures %+v, want the one of the listener", f)
					}
				})
		}
	})
}

// requestOn sends request on a new connection to the node and gives what reads of it: the answer's status line, or what
// ended the connection.
func requestOn(t *testing.T, r *replay, path string) (string, error) {
	t.Helper()
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(surfaceWait))
	if _, err := c.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: bmc\r\n\r\n")); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line), err
}

func TestBindRedfish(t *testing.T) {
	t.Parallel()
	t.Run("sockets bound at once to a port the kernel picks are each given a port of their own", func(t *testing.T) {
		for range 16 {
			lns := make([]net.Listener, 256)
			var wg sync.WaitGroup
			for i := range lns {
				wg.Go(func() {
					ln, err := bindRedfish(testkit.Loopback())
					if err != nil {
						t.Error(err)
						return
					}
					lns[i] = ln
				})
			}
			nodetest.Joined(t, &wg)
			seen := map[string]bool{}
			for _, ln := range lns {
				if ln == nil {
					continue
				}
				at := ln.Addr().String()
				ln.Close()
				if seen[at] {
					t.Fatalf("two sockets were bound to %s", at)
				}
				seen[at] = true
			}
		}
	})
}
