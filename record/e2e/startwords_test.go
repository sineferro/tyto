// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

// A start the system refuses is reported in fixed words, which repeat neither the address nor a path.
func TestStartRefusalWords(t *testing.T) {
	busy, err := net.Listen("tcp", testkit.Loopback())
	testkit.Must(t, err)
	defer busy.Close()
	for _, c := range []struct {
		name, want string
		edit       func(*testing.T, *record.Proxy)
	}{
		{"an address in use", "the listen address cannot be listened on",
			func(_ *testing.T, p *record.Proxy) { p.Listen = busy.Addr().String() }},
		{"an output that is gone", "the trace cannot be made in the output directory",
			func(t *testing.T, p *record.Proxy) { p.Out = atrest.Dir{Path: filepath.Join(t.TempDir(), "gone")} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := setup(t, script())
			c.edit(t, r.proxy)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run, err := r.proxy.Start(ctx)
			if err == nil {
				cancel()
				run.Wait()
				t.Fatal("the start was taken")
			}
			if err.Error() != c.want {
				t.Errorf("the refusal reads %q, want %q", err.Error(), c.want)
			}
		})
	}
}
