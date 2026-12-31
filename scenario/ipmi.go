// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/format/scenariofile"
)

// Console is a remote console of the machine's IPMI over LAN.
type Console interface {
	// Open logs in, and gives a session at the level asked for. Its error is ErrRefused, wrapped or not, where the machine
	// does not take the user, the password, the level or the suite, and ErrUnopened where it answers with another refusal.
	Open(ctx context.Context, l IPMILogin) (IPMISession, error)
}

// IPMILogin is what a session of IPMI is opened with.
type IPMILogin struct {
	Login
	Level ipmi.Privilege
	Suite rmcp.Suite
}

// IPMISession is a session that a Console opened.
type IPMISession interface {
	// Command sends a command once and gives the completion code and the data of its answer, whatever the code. An error is
	// that there was no answer to it.
	Command(ctx context.Context, netFn, command uint8, data []byte) (code uint8, answer []byte, err error)
	Close(ctx context.Context) error
}

var (
	// ErrRefused is the error of a session whose login the machine refused.
	ErrRefused = errors.New("scenario: an ipmi login was refused")
	// ErrUnopened is the error of a session that the machine answered it cannot open, whoever asks.
	ErrUnopened = errors.New("scenario: an ipmi session was not opened")
)

// hangUpTime is how long the sessions of a hang-up have to close, all of them together. A node answers at once or, as while
// it boots, not at all.
const hangUpTime = time.Second

// HangUp closes sessions, the last opened first, whatever ended their use, a cancelled context included. One that the node
// has ended already keeps it from no other, and a node that answers nothing is given up for all of them.
func HangUp(ctx context.Context, open ...IPMISession) {
	if len(open) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hangUpTime)
	defer cancel()
	for _, s := range slices.Backward(open) {
		if _ = s.Close(ctx); ctx.Err() != nil {
			return
		}
	}
}

// kept is a session of IPMI that the ipmi steps right after the one that opened it use too.
type kept struct {
	login IPMILogin
	IPMISession
}

// hangUp closes the sessions of IPMI that are kept.
func (r *play) hangUp(ctx context.Context) {
	open := make([]IPMISession, len(r.consoles))
	for i, k := range r.consoles {
		open[i] = k.IPMISession
	}
	r.consoles = nil
	HangUp(ctx, open...)
}

// errSuite ends the reading of a scenario at a command whose session no login here can open.
var errSuite = errors.New("a cipher suite that tyto does not serve")

// unserved is the step of the first command of s over IPMI in a session of a cipher suite that tyto does not serve, -1 where
// there is none.
func unserved(s *scenariofile.Scenario) int {
	at := -1
	_ = s.EachIPMI(func(step int, _ string, c *scenariofile.IPMI) error {
		if suite, ok := c.Cipher(); !ok || !rmcp.Serves(suite) {
			at = step
			return errSuite
		}
		return nil
	})
	return at
}

// ipmiLogin is what the step's session is opened with, its placeholders filled in.
func (r *play) ipmiLogin(st *scenariofile.IPMI) (IPMILogin, bool) {
	l, ok := r.login(st.Login.Login)
	suite, _ := st.Cipher() // one that Run found can be served
	admin := st.Login.Admin
	return IPMILogin{Login: l, Level: st.Privilege(), Suite: suite},
		ok && (admin || len(l.User) <= scenariofile.MaxIPMIUser && len(l.Password) <= scenariofile.MaxIPMIPassword)
}

// opened is the session of the login that an earlier step opened, or a new one.
func (r *play) opened(ctx context.Context, l IPMILogin) (IPMISession, Failure) {
	if i := slices.IndexFunc(r.consoles, func(k kept) bool { return k.login == l }); i >= 0 {
		return r.consoles[i], Failure{}
	}
	s, err := r.t.IPMI.Open(ctx, l)
	if errors.Is(err, ErrRefused) {
		return nil, bad("login")
	}
	if err != nil {
		return nil, unopened(err)
	}
	r.consoles = append(r.consoles, kept{l, s})
	return s, Failure{}
}

// unopened is the failure of a login that came to neither a session nor a refusal.
func unopened(err error) Failure {
	if errors.Is(err, ErrUnopened) {
		return bad("session")
	}
	return bad("transport")
}

// ipmi sends the command of a step, or logs in where the step expects that to be refused.
func (r *play) ipmi(ctx context.Context, st *scenariofile.IPMI) Failure {
	if st.Refused() {
		return r.refused(ctx, st)
	}
	a, f := r.commanded(ctx, st)
	if f.Why != "" {
		return f
	}
	if why, idx := r.judgeIPMI(st.Expect, a); why != "" {
		return failed(why, idx)
	}
	return r.saveIPMI(st.Save, a.data)
}

// refused logs in with a session of its own, since one that is open says nothing of what a login gets now.
func (r *play) refused(ctx context.Context, st *scenariofile.IPMI) Failure {
	l, ok := r.ipmiLogin(st)
	switch {
	case r.t.IPMI == nil:
		return bad("unavailable")
	case !ok:
		return bad("substitution")
	}
	s, err := r.t.IPMI.Open(ctx, l)
	switch {
	case err == nil:
		HangUp(ctx, s)
		return bad("login")
	case !errors.Is(err, ErrRefused):
		return unopened(err)
	}
	return Failure{}
}

// ipmiAnswer is the answer of a command.
type ipmiAnswer struct {
	code uint8
	data []byte
}

// commanded sends the command of a step in the session of its login. Each one counts against the run's requests.
func (r *play) commanded(ctx context.Context, st *scenariofile.IPMI) (ipmiAnswer, Failure) {
	if r.t.IPMI == nil {
		return ipmiAnswer{}, bad("unavailable")
	}
	if r.requests++; r.requests > maxRunRequests {
		return ipmiAnswer{}, bad("bound exceeded")
	}
	l, ok := r.ipmiLogin(st)
	var data []byte
	if text, set := st.Data.V.(string); ok && set {
		data, ok = scenariofile.FillBytes(text, r.lookup)
	}
	switch {
	case !ok || st.NetFn == nil || st.Command == nil:
		return ipmiAnswer{}, bad("substitution")
	case len(data) > scenariofile.MaxIPMIData:
		return ipmiAnswer{}, bad("bound exceeded")
	}
	s, f := r.opened(ctx, l)
	if f.Why != "" {
		return ipmiAnswer{}, f
	}
	code, answer, err := s.Command(ctx, uint8(*st.NetFn), uint8(*st.Command), data) //nolint:gosec // checked as it was read
	switch {
	case err != nil:
		return ipmiAnswer{}, bad("transport")
	case len(answer) > scenariofile.MaxIPMIData:
		return ipmiAnswer{}, bad("bound exceeded")
	}
	return ipmiAnswer{code, answer}, Failure{}
}

// judgeIPMI says which check of e the answer fails first, as judge does: the code, which is zero where e has none, the
// length, then the offsets in their order.
func (r *play) judgeIPMI(e *scenariofile.Expect, a ipmiAnswer) (string, int) {
	if e == nil {
		e = &scenariofile.Expect{}
	}
	checks := []check{{"code", func() bool {
		if e.Code == nil {
			return a.code == 0
		}
		return scenariofile.Num(a.code) == *e.Code
	}}}
	if e.Length != nil {
		checks = append(checks, check{"length", func() bool { return scenariofile.Num(len(a.data)) == *e.Length }})
	}
	for _, at := range slices.SortedFunc(maps.Keys(e.At), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) // as the numbers they write
	}) {
		t := e.At[at]
		wants, filled := r.wanted(t)
		if !filled {
			checks = append(checks, check{"substitution", func() bool { return false }})
			continue
		}
		checks = append(checks, check{testWord[t.Op], func() bool {
			offset, ok := scenariofile.Offset(at)
			return ok && offset < len(a.data) && testBytes(a.data[offset:], t, wants)
		}})
	}
	for i, c := range checks {
		if !c.met() {
			return c.why, i
		}
	}
	return "", 0
}

// wanted is the bytes that a test compares with, and whether each value of it is bytes once filled in.
func (r *play) wanted(t scenariofile.Test) ([][]byte, bool) {
	values := []scenariofile.Operand{t.Value}
	switch t.Op {
	case "same":
		values[0].V = "{$" + t.Name + "}"
	case "oneOf":
		values = t.Values
	}
	out := make([][]byte, len(values))
	for i, v := range values {
		text, ok := v.V.(string)
		if ok {
			out[i], ok = scenariofile.FillBytes(text, r.lookup)
		}
		if !ok {
			return nil, false
		}
	}
	return out, true
}

// testBytes judges the bytes that begin data. Fewer than a value has meet no test of it, not even not.
func testBytes(data []byte, t scenariofile.Test, wants [][]byte) bool {
	mask, err := hex.DecodeString(t.Mask)
	if err != nil {
		return false
	}
	for _, want := range wants {
		if len(want) == 0 || len(want) > len(data) || len(mask) > 0 && len(mask) != len(want) {
			continue
		}
		if bytes.Equal(under(mask, data[:len(want)]), under(mask, want)) != (t.Op == "not") {
			return true
		}
	}
	return false
}

// under is the bits of b that the mask has, which is all of them where there is none.
func under(mask, b []byte) []byte {
	out := slices.Clone(b)
	for i := range mask {
		out[i] &= mask[i]
	}
	return out
}

// saveIPMI keeps bytes of an answer, as hexadecimal text.
func (r *play) saveIPMI(list []scenariofile.Save, data []byte) Failure {
	for _, sv := range list {
		at, ok := scenariofile.Offset(sv.At)
		if !ok || at >= len(data) || sv.Length != nil && *sv.Length > scenariofile.Num(len(data)-at) {
			return bad("save")
		}
		b := data[at:]
		if sv.Length != nil {
			b = b[:*sv.Length]
		}
		if f := r.keep(sv.Name, saved{raw: []byte(strconv.Quote(hex.EncodeToString(b)))}, 2+2*len(b)); f.Why != "" {
			return f
		}
	}
	return Failure{}
}
