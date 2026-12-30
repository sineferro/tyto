// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/machine/null"
)

// A login for a user who does not exist must cost the same comparison as a wrong password, against a digest as
// long and as unguessable as an account's, or the timing tells a guesser which names exist.
func TestUnknownUserStillCompares(t *testing.T) {
	const known, password = "known-admin", "known-pw-1"
	built := func(seed string) *Sim {
		t.Helper()
		clk := clock.NewDriven(time.Unix(0, 0))
		s, err := New(ticking{clk}, testErrs, null.New(clk), clk,
			WithSessions(Sessions{Seed: []byte(seed), Profile: logRules,
				Accounts: []Account{{UserName: known, Password: password, RoleID: "Administrator"}}}))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := built("seed")
	stored := sha256.Sum256([]byte(password))
	unknown := s.table.unknown.d
	if len(unknown) != sha256.Size || bytes.Equal(unknown, make([]byte, sha256.Size)) || bytes.Equal(unknown, stored[:]) ||
		bytes.Equal(unknown, built("other-seed").table.unknown.d) {
		t.Fatalf("the unknown user's digest is %d bytes, zero, an account's or the same for another seed", len(unknown))
	}
	for name, c := range map[string]struct {
		r       *Request
		against []byte
	}{
		"a session create for an unknown user": {&Request{Method: "POST", Path: "/redfish/v1/SessionService/Sessions",
			Body: []byte(`{"UserName":"nobody","Password":"known-pw-1"}`)}, unknown},
		"a session create with a wrong password": {&Request{Method: "POST", Path: "/redfish/v1/SessionService/Sessions",
			Body: []byte(`{"UserName":"known-admin","Password":"wrong-pw"}`)}, stored[:]},
		"Basic for an unknown user": {&Request{Method: "GET", Path: "/redfish/v1/Systems",
			Header: []wire.Header{{Name: "Authorization", Value: basicValue("nobody:known-pw-1")}}}, unknown},
		"Basic with a wrong password": {&Request{Method: "GET", Path: "/redfish/v1/Systems",
			Header: []wire.Header{{Name: "Authorization", Value: basicValue("known-admin:wrong-pw")}}}, stored[:]},
	} {
		before := comparisons.Load()
		lastAgainst.Store([]byte(nil))
		a := s.Do(context.Background(), c.r)
		got, _ := lastAgainst.Load().([]byte)
		if a.Status != 401 || comparisons.Load() != before+1 || !bytes.Equal(got, c.against) {
			t.Errorf("%s: %d after %d comparisons, the last against %x; want 401 after one, against %x", name, a.Status,
				comparisons.Load()-before, got, c.against)
		}
	}
}

// The table reads the time only while it holds its lock, so no request can stamp a session or the log with a time
// older than one another request has already written.
func TestTableTimeUnderLock(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	s, err := New(ticking{clk}, testErrs, null.New(clk), clk, WithSessions(Sessions{Seed: []byte("seed"), Profile: logRules,
		Accounts: []Account{{UserName: "lock-admin", Password: "lock-pw-1", RoleID: "Administrator"}}}))
	if err != nil {
		t.Fatal(err)
	}
	var reads, unlocked atomic.Int64
	s.table.now = func() time.Time {
		reads.Add(1)
		if s.table.mu.TryLock() {
			s.table.mu.Unlock()
			unlocked.Add(1)
		}
		return clk.Now()
	}
	basic := []wire.Header{{Name: "Authorization", Value: basicValue("lock-admin:lock-pw-1")}}
	created := s.Do(context.Background(), &Request{Method: "POST", Path: "/redfish/v1/SessionService/Sessions",
		Body: []byte(`{"UserName":"lock-admin","Password":"lock-pw-1"}`)})
	var tok, loc string
	for _, h := range created.Header {
		switch h.Name {
		case "X-Auth-Token":
			tok = h.Value
		case "Location":
			loc = h.Value
		}
	}
	token := []wire.Header{{Name: "X-Auth-Token", Value: tok}}
	for _, r := range []*Request{
		{Method: "GET", Path: "/redfish/v1", Header: token},
		{Method: "GET", Path: "/redfish/v1/Systems", Header: basic},
		{Method: "GET", Path: "/redfish/v1/SessionService/Sessions", Header: token},
		{Method: "GET", Path: loc, Header: basic},
		{Method: "DELETE", Path: loc, Header: token},
		{Method: "GET", Path: "/redfish/v1/Systems"},
	} {
		s.Do(context.Background(), r)
	}
	if created.Status != 201 || reads.Load() == 0 || unlocked.Load() != 0 {
		t.Errorf("create %d; the table read the time %d times, %d of them without its lock; want none without",
			created.Status, reads.Load(), unlocked.Load())
	}
}
