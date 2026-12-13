// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

// TestIssuedBounded pins that the digests kept for the journal are bounded, by tokens and by the lengths among
// them, the oldest dropped and counted, so no journal the run writes is refused; and that a token holding the
// password has none kept. A journal's tokens and hidden sessions are bounded together, the oldest tokens dropped
// before any hidden session, so a hidden session of a new length leaves the journal one a resume reads.
func TestIssuedBounded(t *testing.T) {
	login := func(s *state, token string) { s.learn([]wire.Header{{Name: "X-Auth-Token", Value: token}}) }
	fresh := func() *state {
		s := &state{key: credential.NewKey("fake-pass", []byte("salt"))}
		s.pw.Add("fake-pass")
		return s
	}
	t.Run("by tokens", func(t *testing.T) {
		s := fresh()
		for i := range capdir.MaxSecrets + 2 {
			login(s, "tokSameLength000"+string(rune('a'+i)))
		}
		if len(s.issued) != capdir.MaxSecrets || s.issuedOut != 2 || lengths(s.issued) > capdir.MaxLengths {
			t.Errorf("it keeps %d tokens, %d dropped, want %d and 2", len(s.issued), s.issuedOut, capdir.MaxSecrets)
		}
	})
	t.Run("by lengths", func(t *testing.T) {
		s := fresh()
		for i := range capdir.MaxSecrets {
			login(s, strings.Repeat("t<\"/\u00e9", 3+7*i)) // escaped in many ways, of many lengths
		}
		if n := lengths(s.issued); n > capdir.MaxLengths || len(s.issued) == capdir.MaxSecrets || s.issuedOut == 0 {
			t.Errorf("it keeps %d tokens of %d lengths, %d dropped", len(s.issued), n, s.issuedOut)
		}
	})
	t.Run("none of a token holding the password", func(t *testing.T) {
		s := fresh()
		login(s, "tok-fake-pass-000")
		login(s, "tokPlain4f8e2a0000")
		if len(s.issued) != 1 || s.issuedOut != 0 {
			t.Errorf("it keeps %d tokens, %d dropped, want the plain one alone", len(s.issued), s.issuedOut)
		}
	})
	t.Run("a hidden session of a new length drops the oldest token, not itself", func(t *testing.T) {
		var tokens [][]capdir.Digest
		for i := range capdir.MaxLengths {
			if i%8 == 0 {
				tokens = append(tokens, nil)
			}
			tokens[len(tokens)-1] = append(tokens[len(tokens)-1], capdir.Digest{Len: i + 1})
		}
		hidden := []capdir.Digest{{Len: capdir.MaxLengths + 1}}
		kept, still, out, lost := fitted(tokens, hidden)
		if n := lengths(append(kept, still)); n > capdir.MaxLengths || len(still) != 1 || out != 1 || lost != 0 ||
			len(kept) != len(tokens)-1 {
			t.Errorf("it keeps %d tokens and %d hidden of %d lengths, %d and %d dropped", len(kept), len(still), n, out,
				lost)
		}
		if kept, still, out, lost := fitted(tokens, nil); len(kept) != len(tokens) || len(still) != 0 || out+lost != 0 {
			t.Errorf("within the bound it drops %d tokens and %d hidden", out, lost)
		}
	})
	t.Run("a run's journal, its tokens at the bound, keeps a session of a new length hidden within it", func(t *testing.T) {
		s := fresh()
		s.r, s.salt = &Run{Clock: clock.NewDriven(time.Unix(0, 0))}, make([]byte, 32)
		const token = "tokHiddenPath0000"
		login(s, token)
		path := "/redfish/v1/SessionService/Sessions/" + token
		s.issued = nil // in its place, tokens of as many lengths as a journal holds, none the path's
		for i := range capdir.MaxLengths {
			if i%8 == 0 {
				s.issued = append(s.issued, nil)
			}
			s.issued[len(s.issued)-1] = append(s.issued[len(s.issued)-1], capdir.Digest{Len: len(path) + 1 + i})
		}
		s.undeleted = []string{path}
		j := s.journal()
		if n := lengths(append(slices.Clone(j.Secrets), j.HiddenSessions)); n > capdir.MaxLengths ||
			len(j.HiddenSessions) != 1 || j.HiddenSessions[0].Len != len(path) || j.SessionsDropped != 0 ||
			j.SecretsDropped != 1 || len(j.Secrets) != len(s.issued)-1 {
			t.Errorf("the journal holds %d lengths, hidden %+v, %d sessions and %d tokens dropped; want at most %d, the "+
				"session kept and the oldest token dropped", n, j.HiddenSessions, j.SessionsDropped, j.SecretsDropped,
				capdir.MaxLengths)
		}
	})
	t.Run("hidden sessions alone past the bound drop the latest", func(t *testing.T) {
		var hidden []capdir.Digest
		for i := range capdir.MaxLengths + 1 {
			hidden = append(hidden, capdir.Digest{Len: i + 1})
		}
		if _, still, _, lost := fitted(nil, hidden); len(still) != capdir.MaxLengths || lost != 1 ||
			still[len(still)-1].Len != capdir.MaxLengths {
			t.Errorf("it keeps %d hidden, %d dropped", len(still), lost)
		}
	})
}
