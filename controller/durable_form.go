// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"
	"slices"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/ipmi/sel"
	"github.com/sineferro/tyto/internal/jsonwalk"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

// A controller's durable state is written as one JSON object:
//
//	{"store": [{"path", "pointer", "value"}], "reports": [{"id", "text", "validity", "at", "shown"}],
//	 "lockdown": <bool>, "accounts": [<account>], "nextAccount": <int>, "moved": [<key>],
//	 "logs": [{"name", "captured", "next", "entries": [{"id", "entry", "at", "record"}],
//	           "added", "erased", "overflow"}], "served": <PEM>,
//	 "ipmiUsers": {"users": [<account>], "next": <int>}, "ipmiChannel": {"mode", "limit"},
//	 "ipmiSOL": {"enabled", "level", "accumulate", "threshold", "retries", "retryInterval"},
//	 "ipmiSuites": {"ids", "levels"},
//	 "ipmiBoot": {"aside": {"of", "enabled", "target", "mode", "next"}, "count": {"until", "off", "resets"},
//	              "clearCMOS": <bool>},
//	 "ipmiSensors": [{"lun", "number", "status"}], "clockAhead": <int>, "dated": [{"key", "at", "shown"}]}
//
// with each account {"id", "userName", "roleId", "configured", "enabled", "digest", "failures", "failed", "lockedUntil"}, its
// digest in hex, and from a controller that gives IPMI ids "ipmi": {"user", "hadKey", "size", "access", "level", "noSOL"}
// too. It is read within bounds, each member there once and no other. "moved" is written only where a quantity moved,
// "logs" only where the controller grows one, "served" only where it presents a certificate of its own, "ipmiUsers" only
// where IPMI's users are a table of their own, at a level of the node that serves no IPMI too, "level" only for one of
// them that has one and no role, "ipmiChannel", "ipmiSOL", "ipmiSuites", both its members in hex, "size", "access" and
// "noSOL" only where they were set over IPMI, "ipmiSensors" only where a sensor is past a threshold, and "ipmiBoot" and
// each of its members only where the controller holds a boot store beside the machine's, "of" the surface "ipmi" or
// "redfish", or has boot flags that IPMI set, "until" where it counts down to their end, and "clearCMOS" where they ask
// for that. "clockAhead", in nanoseconds, is written only where the controller's clock was set, as is "dated", and "shown" of
// a report's entry only where that clock had its date otherwise than the node's. Of a log "added", "erased" and "overflow"
// are written only where it is the system event log of IPMI and they say something, and "record", in hex, only for an entry
// that a client of IPMI gave. So the state of a controller that holds none of them reads as it always has.
type durableForm struct {
	Store       []keptForm    `json:"store"`
	Reports     []heldForm    `json:"reports"`
	Lockdown    bool          `json:"lockdown"`
	Accounts    []accountForm `json:"accounts"`
	NextAccount int           `json:"nextAccount"`
	Moved       []machine.Key `json:"moved,omitempty"`
	Logs        []logForm     `json:"logs,omitempty"`
	Served      string        `json:"served,omitempty"`
	IPMIUsers   *usersForm    `json:"ipmiUsers,omitempty"`
	IPMIChannel *channelForm  `json:"ipmiChannel,omitempty"`
	IPMISOL     *solForm      `json:"ipmiSOL,omitempty"`
	IPMISuites  *suitesForm   `json:"ipmiSuites,omitempty"`
	IPMIBoot    *bootForm     `json:"ipmiBoot,omitempty"`
	IPMISensors []sensorForm  `json:"ipmiSensors,omitempty"`
	ClockAhead  int64         `json:"clockAhead,omitzero"`
	Dated       []datingForm  `json:"dated,omitempty"`
}

type usersForm struct {
	Users []accountForm `json:"users"`
	Next  int           `json:"next"`
}

type suitesForm struct {
	IDs    string `json:"ids"`
	Levels string `json:"levels"`
}

type bootForm struct {
	Aside *asideForm `json:"aside,omitempty"`
	Count *countForm `json:"count,omitempty"`
	Clear bool       `json:"clearCMOS,omitzero"`
}

type asideForm struct {
	Of      string `json:"of"`
	Enabled string `json:"enabled"`
	Target  string `json:"target"`
	Mode    string `json:"mode"`
	Next    string `json:"next"`
}

type countForm struct {
	Until  time.Time `json:"until,omitzero"`
	Off    bool      `json:"off"`
	Resets string    `json:"resets"`
}

// The surfaces that a boot store may be of.
const ofIPMI, ofRedfish = "ipmi", "redfish"

type solForm struct {
	Enabled       bool  `json:"enabled"`
	Level         uint8 `json:"level"`
	Accumulate    uint8 `json:"accumulate"`
	Threshold     uint8 `json:"threshold"`
	Retries       uint8 `json:"retries"`
	RetryInterval uint8 `json:"retryInterval"`
}

type channelForm struct {
	Mode  uint8 `json:"mode"`
	Limit uint8 `json:"limit"`
}

type sensorForm struct {
	LUN    uint8 `json:"lun"`
	Number uint8 `json:"number"`
	Status uint8 `json:"status"`
}

type logForm struct {
	Name     string      `json:"name"`
	Captured int         `json:"captured"`
	Next     int         `json:"next"`
	Entries  []entryForm `json:"entries"`
	Added    time.Time   `json:"added,omitzero"`
	Erased   time.Time   `json:"erased,omitzero"`
	Overflow bool        `json:"overflow,omitzero"`
}

type entryForm struct {
	ID     int       `json:"id"`
	Entry  string    `json:"entry"`
	At     time.Time `json:"at"`
	Record string    `json:"record,omitempty"`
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
	Shown    time.Time        `json:"shown,omitzero"`
}

type datingForm struct {
	Key   machine.Key `json:"key"`
	At    time.Time   `json:"at"`
	Shown time.Time   `json:"shown"`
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
	IPMI        *ipmiForm `json:"ipmi,omitempty"`
}

// ipmiForm is the account's IPMI user id, whether it had a key, which a snapshot never holds, the size that its password was
// set in, its access bits, and the level of one without a role.
type ipmiForm struct {
	User   uint8  `json:"user"`
	HadKey bool   `json:"hadKey"`
	Size   uint8  `json:"size,omitzero"`
	Access *uint8 `json:"access,omitempty"`
	Level  uint8  `json:"level,omitzero"`
	NoSOL  bool   `json:"noSOL,omitzero"`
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
	f := durableForm{Store: []keptForm{}, Reports: []heldForm{}, Lockdown: d.Lockdown, Accounts: accountForms(d.Accounts),
		NextAccount: d.NextAccount, Moved: d.Moved, Served: string(d.Served), ClockAhead: int64(d.ClockAhead)}
	if u := d.IPMIUsers; u != nil {
		f.IPMIUsers = &usersForm{Users: accountForms(u.Users), Next: u.Next}
	}
	if s := d.SOL; s != nil {
		f.IPMISOL = &solForm{Enabled: s.Enabled, Level: uint8(s.Level), Accumulate: s.Accumulate, Threshold: s.Threshold,
			Retries: s.Retries, RetryInterval: s.RetryInterval}
	}
	if c := d.Channel; c != nil {
		f.IPMIChannel = &channelForm{Mode: c.Mode, Limit: uint8(c.Limit)}
	}
	if l := d.Suites; l != nil {
		f.IPMISuites = &suitesForm{hex.EncodeToString(l.Suites), hex.EncodeToString(l.Levels)}
	}
	if b := d.Boot; b != nil {
		f.IPMIBoot = &bootForm{Count: (*countForm)(b.Count), Clear: b.ClearCMOS}
		if a := b.Aside; a != nil {
			f.IPMIBoot.Aside = &asideForm{ofRedfish, a.Enabled, a.Target, a.Mode, a.Next}
			if b.OfIPMI {
				f.IPMIBoot.Aside.Of = ofIPMI
			}
		}
	}
	for _, s := range d.Sensors {
		f.IPMISensors = append(f.IPMISensors, sensorForm{s.ID.LUN, s.ID.Number, s.Status})
	}
	for _, k := range d.Store {
		f.Store = append(f.Store, keptForm{Path: k.Path, Pointer: k.Pointer, Value: jsontext.Value(k.Value)})
	}
	for _, h := range d.Reports {
		hf := heldForm{ID: h.ID, Text: h.Value.Text, Validity: h.Value.Validity, At: h.At}
		if !h.Shown.Equal(h.At) {
			hf.Shown = h.Shown
		}
		f.Reports = append(f.Reports, hf)
	}
	for _, x := range d.Dated {
		f.Dated = append(f.Dated, datingForm(x))
	}
	for _, l := range d.Logs {
		lf := logForm{Name: l.Name, Captured: l.Captured, Next: l.Next, Entries: []entryForm{}}
		if h := l.History; h != nil {
			lf.Added, lf.Erased, lf.Overflow = h.Added, h.Erased, h.Overflow
		}
		for _, e := range l.Entries {
			ef := entryForm{ID: e.ID, Entry: e.Entry, At: e.At}
			if e.Record != nil {
				ef.Record = hex.EncodeToString(e.Record[:])
			}
			lf.Entries = append(lf.Entries, ef)
		}
		f.Logs = append(f.Logs, lf)
	}
	return jsonv2.Marshal(f)
}

func accountForms(accounts []Created) []accountForm {
	out := []accountForm{}
	for _, a := range accounts {
		f := accountForm{ID: a.ID, UserName: a.UserName, RoleID: a.RoleID,
			Configured: a.Configured, Enabled: a.Enabled, Digest: hex.EncodeToString(a.Digest), Failures: a.Failures,
			Failed: a.Failed, LockedUntil: a.LockedUntil}
		if a.User != 0 {
			f.IPMI = &ipmiForm{User: a.User, HadKey: a.HadKey, Size: a.Size, Access: a.Access, Level: uint8(a.Level),
				NoSOL: a.NoSOL}
		}
		out = append(out, f)
	}
	return out
}

// ReadDurable reads the next value of w as a controller's durable state, with at most store values in its store,
// reports report entries and logs entries in its logs together. Whatever it refuses is jsonwalk's refusal.
func ReadDurable(w *jsonwalk.Walk, store, reports, logs int) (Durable, error) {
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
				err := w.ObjectWith(map[string]func() error{
					"id":       func() (err error) { h.ID, err = w.Text(maxField); return err },
					"text":     func() (err error) { h.Value.Text, err = w.Text(maxField); return err },
					"validity": func() (err error) { validity, err = w.Text(maxNumber); return err },
					"at":       func() (err error) { h.At, err = instant(w); return err },
				}, map[string]func() error{"shown": func() (err error) { h.Shown, err = instant(w); return err }})
				h.Value.Validity = machine.Validity(validity)
				d.Reports = append(d.Reports, h)
				return err
			})
		},
		"lockdown":    func() (err error) { d.Lockdown, err = w.Bool(); return err },
		"accounts":    func() (err error) { d.Accounts, err = readAccounts(w); return err },
		"nextAccount": func() (err error) { d.NextAccount, err = w.Int(maxNumber); return err },
	}, map[string]func() error{
		"moved": func() error {
			return w.Elements(maxMoved, func() error {
				k, err := w.Text(maxField)
				d.Moved = append(d.Moved, machine.Key(k))
				return err
			})
		},
		"logs": func() error {
			return w.Elements(platform.MaxLogs, func() error {
				l, err := readLog(w, &logs)
				d.Logs = append(d.Logs, l)
				return err
			})
		},
		"served": func() error {
			// The pair is kept as PEM, each newline quoting as two bytes: the key's lines are full, a newline in 65 bytes,
			// and the chain, real certificates only, is held to a stored value's bound, so the newlines add under
			// MaxServed/32 and this bound leaves as much again to spare.
			s, err := w.Text(MaxServed + MaxServed/16)
			d.Served = []byte(s)
			return err
		},
		"ipmiUsers": func() error {
			d.IPMIUsers = &IPMIUsers{}
			return w.Object(map[string]func() error{
				"users": func() (err error) { d.IPMIUsers.Users, err = readAccounts(w); return err },
				"next":  func() (err error) { d.IPMIUsers.Next, err = w.Int(maxNumber); return err },
			})
		},
		"ipmiChannel": func() error {
			d.Channel = &ipmi.ChannelAccess{}
			return w.Object(map[string]func() error{
				"mode": func() (err error) { d.Channel.Mode, err = octet(w); return err },
				"limit": func() error {
					limit, err := octet(w)
					d.Channel.Limit = ipmi.Privilege(limit)
					return err
				},
			})
		},
		"clockAhead": func() error {
			n, err := w.Int(maxNumber)
			d.ClockAhead = time.Duration(n)
			return err
		},
		"dated": func() error {
			return w.Elements(maxMoved, func() error {
				var x Dating
				err := w.Object(map[string]func() error{
					"key":   func() error { k, err := w.Text(maxField); x.Key = machine.Key(k); return err },
					"at":    func() (err error) { x.At, err = instant(w); return err },
					"shown": func() (err error) { x.Shown, err = instant(w); return err },
				})
				d.Dated = append(d.Dated, x)
				return err
			})
		},
		"ipmiSOL": func() error {
			d.SOL = &ipmi.SOLSettings{}
			return w.Object(map[string]func() error{
				"enabled": func() (err error) { d.SOL.Enabled, err = w.Bool(); return err },
				"level": func() error {
					level, err := octet(w)
					d.SOL.Level = ipmi.Privilege(level)
					return err
				},
				"accumulate":    func() (err error) { d.SOL.Accumulate, err = octet(w); return err },
				"threshold":     func() (err error) { d.SOL.Threshold, err = octet(w); return err },
				"retries":       func() (err error) { d.SOL.Retries, err = octet(w); return err },
				"retryInterval": func() (err error) { d.SOL.RetryInterval, err = octet(w); return err },
			})
		},
		"ipmiSuites": func() error {
			d.Suites = &SuiteLevels{}
			octets := func(to *[]byte) func() error {
				return func() error {
					text, err := w.Text(2*ipmi.MostSuites + 2)
					if err == nil {
						*to, err = hex.DecodeString(text)
					}
					return err
				}
			}
			return w.Object(map[string]func() error{"ids": octets(&d.Suites.Suites), "levels": octets(&d.Suites.Levels)})
		},
		"ipmiBoot": func() (err error) { d.Boot, err = readBoot(w); return err },
		"ipmiSensors": func() error {
			return w.Elements(platform.MaxSDRs, func() error {
				var s SensorStatus
				err := w.Object(map[string]func() error{
					"lun":    func() (err error) { s.ID.LUN, err = octet(w); return err },
					"number": func() (err error) { s.ID.Number, err = octet(w); return err },
					"status": func() (err error) { s.Status, err = octet(w); return err },
				})
				d.Sensors = append(d.Sensors, s)
				return err
			})
		},
	})
	return d, err
}

func readBoot(w *jsonwalk.Walk) (*BootKept, error) {
	var b BootKept
	return &b, w.ObjectWith(nil, map[string]func() error{
		"aside": func() error {
			b.Aside = &AsideBoot{}
			text := func(to *string) func() error {
				return func() (err error) { *to, err = w.Text(maxField); return err }
			}
			var of string
			err := w.Object(map[string]func() error{"of": text(&of), "enabled": text(&b.Aside.Enabled),
				"target": text(&b.Aside.Target), "mode": text(&b.Aside.Mode), "next": text(&b.Aside.Next)})
			if err == nil && of != ofIPMI && of != ofRedfish {
				err = jsonwalk.ErrShape
			}
			b.OfIPMI = of == ofIPMI
			return err
		},
		"count": func() error {
			b.Count = &BootCount{}
			return w.ObjectWith(map[string]func() error{
				"off":    func() (err error) { b.Count.Off, err = w.Bool(); return err },
				"resets": func() (err error) { b.Count.Resets, err = w.Text(maxNumber); return err },
			}, map[string]func() error{
				"until": func() (err error) { b.Count.Until, err = instant(w); return err },
			})
		},
		"clearCMOS": func() (err error) { b.ClearCMOS, err = w.Bool(); return err },
	})
}

// readLog reads one log, its entries taken from the bound left, which it lessens by them.
func readLog(w *jsonwalk.Walk, left *int) (LogKept, error) {
	var l LogKept
	var h LogHistory
	err := w.ObjectWith(map[string]func() error{
		"name":     func() (err error) { l.Name, err = w.Text(maxField); return err },
		"captured": func() (err error) { l.Captured, err = w.Int(maxNumber); return err },
		"next":     func() (err error) { l.Next, err = w.Int(maxNumber); return err },
		"entries": func() error {
			err := w.Elements(*left, func() error {
				var e Appended
				err := w.ObjectWith(map[string]func() error{
					"id":    func() (err error) { e.ID, err = w.Int(maxNumber); return err },
					"entry": func() (err error) { e.Entry, err = w.Text(maxField); return err },
					"at":    func() (err error) { e.At, err = instant(w); return err },
				}, map[string]func() error{
					"record": func() (err error) { e.Record, err = record(w); return err },
				})
				l.Entries = append(l.Entries, e)
				return err
			})
			*left -= len(l.Entries)
			return err
		},
	}, map[string]func() error{
		"added":    func() (err error) { h.Added, err = instant(w); return err },
		"erased":   func() (err error) { h.Erased, err = instant(w); return err },
		"overflow": func() (err error) { h.Overflow, err = w.Bool(); return err },
	})
	if h != (LogHistory{}) {
		l.History = &h
	}
	return l, err
}

// record reads a record of the system event log.
func record(w *jsonwalk.Walk) (*sel.Record, error) {
	var r sel.Record
	text, err := w.Text(2*len(r) + 2)
	if err != nil {
		return nil, err
	}
	b, err := hex.DecodeString(text)
	if err != nil || len(b) != len(r) {
		return nil, jsonwalk.ErrShape
	}
	return new(sel.Record(b)), nil
}

func readAccounts(w *jsonwalk.Walk) ([]Created, error) {
	var out []Created
	err := w.Elements(MaxAccounts, func() error {
		a, err := readAccount(w)
		out = append(out, a)
		return err
	})
	return out, err
}

func readAccount(w *jsonwalk.Walk) (Created, error) {
	var a Created
	var digest string
	err := w.ObjectWith(map[string]func() error{
		"id":          func() (err error) { a.ID, err = w.Text(maxField); return err },
		"userName":    func() (err error) { a.UserName, err = w.Text(maxField); return err },
		"roleId":      func() (err error) { a.RoleID, err = w.Text(maxField); return err },
		"configured":  func() (err error) { a.Configured, err = w.Bool(); return err },
		"enabled":     func() (err error) { a.Enabled, err = w.Bool(); return err },
		"digest":      func() (err error) { digest, err = w.Text(2*sha256.Size + 2); return err },
		"failures":    func() (err error) { a.Failures, err = w.Int(maxNumber); return err },
		"failed":      func() (err error) { a.Failed, err = instant(w); return err },
		"lockedUntil": func() (err error) { a.LockedUntil, err = instant(w); return err },
	}, map[string]func() error{
		"ipmi": func() error {
			return w.ObjectWith(map[string]func() error{
				"user": func() error {
					id, err := w.Int(maxNumber)
					if err == nil && (id < firstUser || id > lastUser) {
						err = jsonwalk.ErrShape
					}
					a.User = uint8(id) //nolint:gosec // within the ids given, or refused
					return err
				},
				"hadKey": func() (err error) { a.HadKey, err = w.Bool(); return err },
			}, map[string]func() error{
				"size":  func() (err error) { a.Size, err = octet(w); return err },
				"noSOL": func() (err error) { a.NoSOL, err = w.Bool(); return err },
				"level": func() error {
					level, err := octet(w)
					a.Level = ipmi.Privilege(level)
					return err
				},
				"access": func() error {
					access, err := octet(w)
					a.Access = &access
					return err
				},
			})
		},
	})
	if err != nil {
		return a, err
	}
	if a.Digest, err = hex.DecodeString(digest); err != nil || len(a.Digest) != sha256.Size {
		return a, jsonwalk.ErrShape
	}
	return a, nil
}

// octet reads a number of one byte.
func octet(w *jsonwalk.Walk) (uint8, error) {
	n, err := w.Int(maxNumber)
	if err == nil && (n < 0 || n > math.MaxUint8) {
		err = jsonwalk.ErrShape
	}
	return uint8(n), err //nolint:gosec // within a byte, or refused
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
