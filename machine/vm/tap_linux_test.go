// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"strings"
	"testing"
)

func TestTapRefused(t *testing.T) {
	t.Run("a tap that is not there is refused", func(t *testing.T) {
		for what, name := range map[string]string{"one that is not there": "tytoabsent7", "an interface that is no tap": "lo"} {
			t.Run(what, func(t *testing.T) {
				r := newRig(t)
				c := r.config()
				c.Network = &Network{Tap: name}
				v, err := Open(r.settings(), c)
				if err == nil {
					v.Close()
					t.Fatal("the VM opened on a tap that cannot be opened")
				}
				var tap *TapError
				if !errors.As(err, &tap) || tap.Name != name || !strings.Contains(err.Error(), name) {
					t.Errorf("Open = %v, want a refusal that names the tap", err)
				}
				select {
				case p := <-r.procs:
					t.Errorf("the program was started: %+v", p)
				default:
				}
			})
		}
	})
}
