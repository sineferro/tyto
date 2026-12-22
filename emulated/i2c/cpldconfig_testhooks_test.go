// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package i2c

import "testing"

func TestCPLDConfigReached(t *testing.T) {
	c, ok := NewCPLDConfig("lcmxo3lf-4300c", func() {})
	if !ok {
		t.Fatal("no such chip")
	}
	send := func(b ...byte) {
		c.Start(false)
		for _, v := range b {
			c.Write(v)
		}
		c.Stop()
	}
	closed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	send(cmdEnable, 8, 0, 0)
	two := c.Reached(2)
	for page, want := range []bool{false, true, true} {
		send(cmdProgram, 0, 0, 1, 0xaa)
		if got := closed(two); got != want {
			t.Errorf("after page %d the wait for two is over: %t", page+1, got)
		}
	}
	if !closed(c.Reached(3)) {
		t.Error("a wait for pages already written is not over")
	}
}
