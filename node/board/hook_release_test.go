// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package board

import (
	"net"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/https"
)

// A release build has no hooks: a connection that a fault holds is held until its client goes, and counted while it is.
func TestReleaseHoldsConnection(t *testing.T) {
	faults, err := fault.New(clock.NewDriven(time.Unix(0, 0)), []byte("seed"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := faults.Add(https.Fault{Rule: fault.Rule{Probability: 1}, Kind: https.Hang, Bytes: -1}); err != nil {
		t.Fatal(err)
	}
	e := &Controller{node: Node{Faults: func() *fault.Table { return faults }}}
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.carry(t.Context(), server)
	}()
	if _, err := client.Write([]byte("GET")); err != nil {
		t.Fatalf("the held connection was not read: %v", err)
	}
	if l := faults.List(); l[0].Holding != 1 {
		t.Errorf("the faults are %+v, want one connection held", l)
	}
	client.Close()
	<-done
	if l := faults.List(); l[0].Holding != 0 {
		t.Errorf("the faults are %+v, want none held once the client went", l)
	}
}
