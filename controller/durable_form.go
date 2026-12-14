// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"time"

	"github.com/sineferro/tyto/internal/jsonwalk"
	"github.com/sineferro/tyto/machine"
)

// A controller's durable state is written as one JSON object:
//
//	{"store": [{"path", "pointer", "value"}], "reports": [{"id", "text", "validity", "at"}],
//	 "lockdown": <bool>, "accounts": [<account>], "nextAccount": <int>, "moved": [<key>]}
//
// with each account {"id", "userName", "roleId", "configured", "enabled", "digest", "failures", "failed",
// "lockedUntil"}, its digest in hex. It is read within bounds, each member there once and no other. "moved" is written
// only where a quantity moved, so the state of a controller that holds no place apart reads as it always has.
type durableForm struct {
	Store       []keptForm    `json:"store"`
	Reports     []heldForm    `json:"reports"`
	Lockdown    bool          `json:"lockdown"`
	Accounts    []accountForm `json:"accounts"`
	NextAccount int           `json:"nextAccount"`
	Moved       []machine.Key `json:"moved,omitempty"`
}

type keptForm struct {
	Path    string         `json:"path"`
	Pointer string         `json:"pointer"`
	Value   jsontext.Value `json:"value"`
}

type heldForm struct {
	ID       string           `json:"id"`
	Text     string           `json:"text"`
	Validity machine.Validity `json:"validity"`
	At       time.Time        `json:"at"`
}

type accountForm struct {
	ID          string    `json:"id"`
	UserName    string    `json:"userName"`
	RoleID      string    `json:"roleId"`
	Configured  bool      `json:"configured"`
	Enabled     bool      `json:"enabled"`
	Digest      string    `json:"digest"`
	Failures    int       `json:"failures"`
	Failed      time.Time `json:"failed"`
	LockedUntil time.Time `json:"lockedUntil"`
}

// The most bytes of a field of the form as written, quotes included: a string, a number, and an instant. A value in
// a store is bounded as a write's is.
const (
	maxField   = 8 << 10
	maxNumber  = 32
	maxInstant = 64
	maxMoved   = 1 << 12 // keys, past what a restore checks against the controller's own
)

// Encode is d in the form a snapshot keeps it.
func (d Durable) Encode() ([]byte, error) {
	f := durableForm{Store: []keptForm{}, Reports: []heldForm{}, Lockdown: d.Lockdown, Accounts: []accountForm{},
		NextAccount: d.NextAccount, Moved: d.Moved}
	for _, k := range d.Store {
		f.Store = append(f.Store, keptForm{Path: k.Path, Pointer: k.Pointer, Value: jsontext.Value(k.Value)})
	}
	for _, h := range d.Reports {
		f.Reports = append(f.Reports, heldForm{ID: h.ID, Text: h.Value.Text, Validity: h.Value.Validity, At: h.At})
	}
	for _, a := range d.Accounts {
		f.Accounts = append(f.Accounts, accountForm{ID: a.ID, UserName: a.UserName, RoleID: a.RoleID,
			Configured: a.Configured, Enabled: a.Enabled, Digest: hex.EncodeToString(a.Digest), Failures: a.Failures,
			Failed: a.Failed, LockedUntil: a.LockedUntil})
	}
	return jsonv2.Marshal(f)
}

// ReadDurable reads the next value of w as a controller's durable state, with at most store values in its store and
// reports report entries. Whatever it refuses is jsonwalk's refusal.
func ReadDurable(w *jsonwalk.Walk, store, reports int) (Durable, error) {
	var d Durable
	err := w.ObjectWith(map[string]func() error{
		"store": func() error {
			return w.Elements(store, func() error {
				var k Kept
				err := w.Object(map[string]func() error{
					"path":    func() (err error) { k.Path, err = w.Text(maxField); return err },
					"pointer": func() (err error) { k.Pointer, err = w.Text(maxField); return err },
					"value": func() error {
						v, err := w.Raw(MaxValue)
						if err == nil && !jsontext.Value(v).IsValid() {
							err = jsonwalk.ErrShape
						}
						k.Value = slices.Clone(v)
						return err
					},
				})
				d.Store = append(d.Store, k)
				return err
			})
		},
		"reports": func() error {
			return w.Elements(reports, func() error {
				var h Held
				var validity string
				err := w.Object(map[string]func() error{
					"id":       func() (err error) { h.ID, err = w.Text(maxField); return err },
					"text":     func() (err error) { h.Value.Text, err = w.Text(maxField); return err },
					"validity": func() (err error) { validity, err = w.Text(maxNumber); return err },
					"at":       func() (err error) { h.At, err = instant(w); return err },
				})
				h.Value.Validity = machine.Validity(validity)
				d.Reports = append(d.Reports, h)
				return err
			})
		},
		"lockdown": func() (err error) { d.Lockdown, err = w.Bool(); return err },
		"accounts": func() error {
			return w.Elements(MaxAccounts, func() error {
				a, err := readAccount(w)
				d.Accounts = append(d.Accounts, a)
				return err
			})
		},
		"nextAccount": func() (err error) { d.NextAccount, err = w.Int(maxNumber); return err },
	}, map[string]func() error{
		"moved": func() error {
			return w.Elements(maxMoved, func() error {
				k, err := w.Text(maxField)
				d.Moved = append(d.Moved, machine.Key(k))
				return err
			})
		},
	})
	return d, err
}

func readAccount(w *jsonwalk.Walk) (Created, error) {
	var a Created
	var digest string
	err := w.Object(map[string]func() error{
		"id":          func() (err error) { a.ID, err = w.Text(maxField); return err },
		"userName":    func() (err error) { a.UserName, err = w.Text(maxField); return err },
		"roleId":      func() (err error) { a.RoleID, err = w.Text(maxField); return err },
		"configured":  func() (err error) { a.Configured, err = w.Bool(); return err },
		"enabled":     func() (err error) { a.Enabled, err = w.Bool(); return err },
		"digest":      func() (err error) { digest, err = w.Text(2*sha256.Size + 2); return err },
		"failures":    func() (err error) { a.Failures, err = w.Int(maxNumber); return err },
		"failed":      func() (err error) { a.Failed, err = instant(w); return err },
		"lockedUntil": func() (err error) { a.LockedUntil, err = instant(w); return err },
	})
	if err != nil {
		return a, err
	}
	if a.Digest, err = hex.DecodeString(digest); err != nil || len(a.Digest) != sha256.Size {
		return a, jsonwalk.ErrShape
	}
	return a, nil
}

func instant(w *jsonwalk.Walk) (time.Time, error) {
	s, err := w.Text(maxInstant)
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, jsonwalk.ErrShape
	}
	return t, nil
}
