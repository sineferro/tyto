// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"crypto/tls"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/wire"
)

func checkDuration(d time.Duration) error {
	if d < 0 {
		return fmt.Errorf("duration %q is negative", d.String())
	}
	return nil
}

func checkStatus(status int) error {
	if status < 100 || status > 999 {
		return fmt.Errorf("status %d is not three digits", status)
	}
	return nil
}

// validate holds the structural rules for a script, whether the loader built it or Go code did.
func validate(sc *Script) error {
	for i, r := range sc.Rules {
		if err := validateRule(r); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	for i, c := range sc.Connections {
		if err := validateConn(c); err != nil {
			return fmt.Errorf("connection %d: %w", i+1, err)
		}
	}
	for i, w := range sc.Refuse {
		if err := errors.Join(checkDuration(w.From), checkDuration(w.For)); err != nil {
			return fmt.Errorf("refuse %d: %w", i+1, err)
		}
	}
	for i, e := range sc.TreeDelay {
		if err := errors.Join(checkDuration(e.From), checkDuration(e.Delay)); err != nil {
			return fmt.Errorf("treeDelay %d: %w", i+1, err)
		}
		if i > 0 && e.From <= sc.TreeDelay[i-1].From {
			return fmt.Errorf("treeDelay from values do not rise at entry %d", i+1)
		}
	}
	if sc.Sessions != nil {
		if err := validateSessions(sc); err != nil {
			return fmt.Errorf("sessions: %w", err)
		}
	}
	if sc.TLS != nil {
		if err := validateTLS(sc.TLS); err != nil {
			return fmt.Errorf("tls: %w", err)
		}
	}
	return nil
}

func validateTLS(t *TLS) error {
	if err := checkCert(t.Cert); err != nil {
		return err
	}
	w := t.Swap
	if w == nil {
		return nil
	}
	if err := checkCert(w.Cert); err != nil {
		return fmt.Errorf("swap: %w", err)
	}
	if w.Ordinal < 0 {
		return fmt.Errorf("swap: ordinal %d is negative", w.Ordinal)
	}
	if err := checkDuration(w.At); err != nil {
		return fmt.Errorf("swap at: %w", err)
	}
	if (w.Ordinal > 0) == (w.At > 0) {
		return errors.New("swap needs exactly one of ordinal and at")
	}
	return nil
}

// checkCert refuses a certificate built in Go without what a handshake needs; nil is generated.
func checkCert(c *tls.Certificate) error {
	if c != nil && (len(c.Certificate) == 0 || c.PrivateKey == nil) {
		return errors.New("certificate needs its DER and its key")
	}
	return nil
}

func validateRule(r Rule) error {
	if r.Match.Ordinal < 0 {
		return errors.New("negative ordinal")
	}
	if err := r.Match.valid(); err != nil {
		return err
	}
	if err := checkHeaders(r.Match.Headers); err != nil {
		return fmt.Errorf("match: %w", err)
	}
	hasRespond := !reflect.DeepEqual(r.Respond, Respond{})
	if r.Func != nil {
		if hasRespond || r.Raw != nil || r.Fault != "" {
			return errors.New("func takes no respond, raw or fault")
		}
		return nil
	}
	if r.Raw != nil {
		return validateRaw(r, hasRespond)
	}
	switch r.Fault {
	case "":
		if !hasRespond {
			return errors.New("neither respond nor fault")
		}
	case FaultHang, FaultReset:
		if hasRespond {
			return fmt.Errorf("%s takes no respond", r.Fault)
		}
		return nil
	case FaultResetMidBody, FaultCloseAfterHeaders, FaultCloseInHead, FaultHangInHead:
		if !hasRespond {
			return fmt.Errorf("%s needs a respond", r.Fault)
		}
	default:
		return fmt.Errorf("unknown fault %q", r.Fault)
	}
	return validateRespond(r.Respond)
}

func validateRaw(r Rule, hasRespond bool) error {
	switch {
	case hasRespond || r.Fault != "":
		return errors.New("raw takes neither respond nor fault")
	case r.Raw.End == RawEndless && len(r.Raw.Bytes) == 0:
		return errors.New("endless raw needs bytes")
	}
	switch r.Raw.End {
	case RawKeep, RawClose, RawReset, RawHang, RawEndless:
		return nil
	}
	return fmt.Errorf("unknown raw end %q", r.Raw.End)
}

func validateRespond(r Respond) error {
	if err := checkStatus(r.Status); err != nil {
		return err
	}
	if strings.ContainsFunc(r.Reason, control) {
		return fmt.Errorf("reason %q holds a control byte", r.Reason)
	}
	if err := checkHeaders(r.Headers); err != nil {
		return err
	}
	if err := checkDuration(r.Delay); err != nil {
		return fmt.Errorf("delay: %w", err)
	}
	if err := checkDuration(r.Repeat); err != nil {
		return fmt.Errorf("repeat: %w", err)
	}
	if t := r.Trickle; t != nil {
		if t.Bytes <= 0 || t.Every <= 0 {
			return errors.New("trickle needs bytes and every")
		}
	}
	return nil
}

// control matches what the wire writer refuses to send.
func control(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }

func checkHeaders(headers []wire.Header) error {
	for _, h := range headers {
		if strings.ContainsFunc(h.Name, control) {
			return fmt.Errorf("header name %q holds a control byte", h.Name)
		}
		if strings.ContainsFunc(h.Value, control) {
			return fmt.Errorf("header value %q holds a control byte", h.Value)
		}
	}
	return nil
}

func validateConn(c ConnRule) error {
	if c.Ordinal < 1 {
		return fmt.Errorf("ordinal %d is not positive", c.Ordinal)
	}
	switch c.Fault {
	case ConnReset, ConnTLSFail, ConnSilent, ConnTLSAlert, ConnCloseInHandshake:
		return nil
	}
	return fmt.Errorf("unknown fault %q", c.Fault)
}

func validateSessions(sc *Script) error {
	s := sc.Sessions
	if sc.Auth == nil {
		return errors.New("sessions need auth")
	}
	if err := checkDuration(s.Idle); err != nil {
		return fmt.Errorf("idle: %w", err)
	}
	if s.Cap != nil && *s.Cap < 1 {
		return fmt.Errorf("cap %d is below 1", *s.Cap)
	}
	if s.Cap != nil && s.Refusal == nil {
		return errors.New("cap without refusal")
	}
	switch s.Location {
	case LocationPath, LocationAbsolute:
	default:
		return fmt.Errorf("location %q is not path or absolute", string(s.Location))
	}
	switch s.Delete {
	case DeleteOK, DeleteFail, DeleteHang:
	default:
		return fmt.Errorf("delete %q is not ok, fail or hang", string(s.Delete))
	}
	if r := s.Refusal; r != nil {
		if err := validateRespond(*r); err != nil {
			return fmt.Errorf("refusal: %w", err)
		}
		if r.Delay != 0 || r.Trickle != nil || r.Repeat != 0 {
			return errors.New("refusal takes no timing")
		}
	}
	return nil
}
