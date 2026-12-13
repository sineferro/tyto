// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"slices"
	"testing"
)

func TestPinBranches(t *testing.T) {
	state := func(raw string) tls.ConnectionState {
		return tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte(raw)}}}
	}
	s := &server{conns: map[*conn]struct{}{}}
	if err := s.checkPin(state("first")); err != nil {
		t.Fatalf("with no pin a certificate is checked against nothing: %v", err)
	}
	if !s.pinned(nil, state("first")) {
		t.Fatal("the first certificate was not taken")
	}
	if !s.pinned(nil, state("first")) {
		t.Fatal("the same certificate again was not taken")
	}
	if s.pinHeld {
		t.Fatal("the pin broke on the same certificate")
	}
	if err := s.checkPin(state("second")); !errors.Is(err, errPin) {
		t.Errorf("another certificate after the pin: %v, want errPin", err)
	}
	if s.pinned(nil, state("second")) || !s.pinHeld {
		t.Error("a handshake with another certificate that passed its check before the pin was set was taken")
	}
}

// logged records each write made to it, whole.
type logged struct{ writes []string }

func (l *logged) Write(p []byte) (int, error) {
	l.writes = append(l.writes, string(p))
	return len(p), nil
}

func TestRelayOutFinal(t *testing.T) {
	t.Run("final is called once, after every interim head and before the final head reaches the client", func(t *testing.T) {
		interims := []string{"HTTP/1.1 100 Continue\r\n\r\n", "HTTP/1.1 102 Processing\r\n\r\n",
			"HTTP/1.1 103 Early Hints\r\nLink: </x>; rel=preload\r\n\r\n"}
		const final, body = "HTTP/1.1 201 Created\r\nContent-Length: 2\r\n\r\n", "ok"
		out := &logged{}
		calls := 0
		w := &relayOut{c: out, authority: "127.0.0.1:8443", head: true, final: func() {
			calls++
			out.writes = append(out.writes, "final")
		}}
		for _, h := range append(slices.Clone(interims), final) {
			if _, err := w.Write([]byte(h)); err != nil {
				t.Fatal(err)
			}
		}
		w.head = false
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		want := append(slices.Clone(interims), "final", final, body)
		if !slices.Equal(out.writes, want) || calls != 1 {
			t.Errorf("writes %q, final called %d times; want %q and once", out.writes, calls, want)
		}
	})
}
