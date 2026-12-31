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

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/ipmi/sel"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

// A controller's durable state is written as one JSON object:
//
//	{"store": [{"path", "pointer", "value"}], "reports": [{"id", "text", "validity", "at", "shown"}],
//	 "lockdown": <bool>, "accounts": [<account>], "nextAccount": <int>, "moved": [<key>],
//	 "logs": [{"name", "captured", "next", "entries": [{"id", "entry", "at", "record", "of"}],
//	           "added", "erased", "overflow"}], "served": <PEM>,
//	 "ipmiUsers": {"users": [<account>], "next": <int>}, "ipmiChannel": {"mode", "limit"},
//	 "ipmiSOL": {"enabled", "level", "accumulate", "threshold", "retries", "retryInterval"},
//	 "ipmiSuites": {"ids", "levels"},
//	 "ipmiBoot": {"aside": {"of", "enabled", "target", "mode", "next"}, "count": {"until", "off", "resets"},
//	              "clearCMOS": <bool>, "verbosity", "inProgress": <bool>, "clearing", "acknowledged", "invalid"},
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
// "redfish", or has boot flags that IPMI set, "until" where it counts down to their end, "clearCMOS" and "verbosity"
// where they ask for that, and the rest where a Set of another boot option left it so. "clockAhead", in nanoseconds, is
// written only where the controller's clock was set or NTP keeps it from an RTC that is off the node's, as is "dated", and
// "shown" of a report's entry only where that clock had its date otherwise than the node's. Of a log "added", "erased" and
// "overflow" are written only where it is the system event log of IPMI and they say something, and "record", in hex, only
// for an entry that a client of IPMI gave, and "of", {"key", "text", "limit", "gone"}, only for one that is written from that
// change of the machine. So the state of a controller that holds none of them reads as it always has.
type durableForm struct {
	Store       []keptForm     `json:"store"`
	Reports     []heldForm     `json:"reports"`
	Lockdown    bool           `json:"lockdown"`
	Accounts    []accountForm  `json:"accounts"`
	NextAccount int            `json:"nextAccount"`
	Moved       []statekey.Key `json:"moved,omitempty"`
	Logs        []logForm      `json:"logs,omitempty"`
	Served      string         `json:"served,omitempty"`
	IPMIUsers   *usersForm     `json:"ipmiUsers,omitempty"`
	IPMIChannel *channelForm   `json:"ipmiChannel,omitempty"`
	IPMISOL     *solForm       `json:"ipmiSOL,omitempty"`
	IPMISuites  *suitesForm    `json:"ipmiSuites,omitempty"`
	IPMIBoot    *bootForm      `json:"ipmiBoot,omitempty"`
	IPMISensors []sensorForm   `json:"ipmiSensors,omitempty"`
	ClockAhead  int64          `json:"clockAhead,omitzero"`
	Dated       []datingForm   `json:"dated,omitempty"`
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

	Verbosity    uint8 `json:"verbosity,omitzero"`
	InProgress   bool  `json:"inProgress,omitzero"`
	Clearing     uint8 `json:"clearing,omitzero"`
	Acknowledged uint8 `json:"acknowledged,omitzero"`
	Invalid      uint8 `json:"invalid,omitzero"`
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
	Of     *ofForm   `json:"of,omitempty"`
}

// ofForm is what an entry says of an alarm, in its own words: the alarm may be another by the time that it is restored.
type ofForm struct {
	Alarm       string          `json:"alarm"`
	Key         statekey.Key    `json:"key"`
	EntryType   string          `json:"entryType"`
	Severity    string          `json:"severity"`
	Message     string          `json:"message"`
	MessageID   string          `json:"messageId,omitempty"`
	MessageArgs []string        `json:"messageArgs,omitempty"`
	Origin      string          `json:"origin,omitempty"`
	Event       *alarmEventForm `json:"event,omitempty"`
}

type alarmEventForm struct {
	Generator    string `json:"generator"`
	SensorType   string `json:"sensorType"`
	SensorNumber int    `json:"sensorNumber"`
	EventType    int    `json:"eventType"`
	Direction    string `json:"direction"`
	Data         string `json:"data"`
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
	Key   statekey.Key `json:"key"`
	At    time.Time    `json:"at"`
	Shown time.Time    `json:"shown"`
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

// The most bytes of a field of the form as written, quotes included: a string and a number. A value in a store is
// bounded as a write's is.
const (
	maxField  = 8 << 10
	maxNumber = 32
	maxMoved  = 1 << 12 // keys, past what a restore checks against the controller's own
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
		f.IPMIBoot = &bootForm{Count: (*countForm)(b.Count), Clear: b.More.ClearCMOS, Verbosity: b.More.Verbosity,
			InProgress: b.Held.InProgress, Clearing: b.Held.Clearing, Acknowledged: b.Held.Acknowledged, Invalid: b.Held.Invalid}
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
			if c := e.Of; c != nil {
				ef.Of = &ofForm{Alarm: c.Alarm, Key: c.Key, EntryType: c.EntryType, Severity: c.Severity, Message: c.Message,
					MessageID: c.MessageID, MessageArgs: c.MessageArgs, Origin: c.Origin}
				if v := c.Event; v != nil {
					ef.Of.Event = &alarmEventForm{v.Generator, v.SensorType, v.SensorNumber, v.EventType, v.Direction, v.Data}
				}
			}
			lf.Entries = append(lf.Entries, ef)
		}
		f.Logs = append(f.Logs, lf)
	}
	return jsonv2.Marshal(f)
}

func accountForms(accounts []SavedAccount) []accountForm {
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
				var k StoredValue
				err := w.Object(map[string]func() error{
					"path":    textTo(w, maxField, &k.Path),
					"pointer": textTo(w, maxField, &k.Pointer),
					"value": func() error {
						v, err := w.Raw(maxValue)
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
				var h ReportValue
				err := w.ObjectWith(map[string]func() error{
					"id":       textTo(w, maxField, &h.ID),
					"text":     textTo(w, maxField, &h.Value.Text),
					"validity": textTo(w, maxNumber, &h.Value.Validity),
					"at":       instantTo(w, &h.At),
				}, map[string]func() error{"shown": instantTo(w, &h.Shown)})
				d.Reports = append(d.Reports, h)
				return err
			})
		},
		"lockdown":    boolTo(w, &d.Lockdown),
		"accounts":    func() (err error) { d.Accounts, err = readAccounts(w); return err },
		"nextAccount": intTo(w, &d.NextAccount),
	}, map[string]func() error{
		"moved": func() error {
			return w.Elements(maxMoved, func() error {
				k, err := w.Text(maxField)
				d.Moved = append(d.Moved, statekey.Key(k))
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
			// maxServed/32 and this bound leaves as much again to spare.
			s, err := w.Text(maxServed + maxServed/16)
			d.Served = []byte(s)
			return err
		},
		"ipmiUsers": func() error {
			d.IPMIUsers = &IPMIUsers{}
			return w.Object(map[string]func() error{
				"users": func() (err error) { d.IPMIUsers.Users, err = readAccounts(w); return err },
				"next":  intTo(w, &d.IPMIUsers.Next),
			})
		},
		"ipmiChannel": func() error {
			d.Channel = &ipmitable.ChannelAccess{}
			return w.Object(map[string]func() error{"mode": octetTo(w, &d.Channel.Mode), "limit": octetTo(w, &d.Channel.Limit)})
		},
		"clockAhead": func() error {
			n, err := w.Int(maxNumber)
			d.ClockAhead = time.Duration(n)
			return err
		},
		"dated": func() error {
			return w.Elements(maxMoved, func() error {
				var x Dating
				err := w.Object(map[string]func() error{"key": textTo(w, maxField, &x.Key), "at": instantTo(w, &x.At),
					"shown": instantTo(w, &x.Shown)})
				d.Dated = append(d.Dated, x)
				return err
			})
		},
		"ipmiSOL": func() error {
			d.SOL = &ipmitable.SOLSettings{}
			return w.Object(map[string]func() error{
				"enabled":       boolTo(w, &d.SOL.Enabled),
				"level":         octetTo(w, &d.SOL.Level),
				"accumulate":    octetTo(w, &d.SOL.Accumulate),
				"threshold":     octetTo(w, &d.SOL.Threshold),
				"retries":       octetTo(w, &d.SOL.Retries),
				"retryInterval": octetTo(w, &d.SOL.RetryInterval),
			})
		},
		"ipmiSuites": func() error {
			d.Suites = &SuiteLevels{}
			octets := func(to *[]byte) func() error {
				return func() error {
					text, err := w.Text(2*rmcp.MostSuites + 2)
					if err != nil {
						return err
					}
					if *to, err = hex.DecodeString(text); err != nil {
						return jsonwalk.ErrShape
					}
					return nil
				}
			}
			return w.Object(map[string]func() error{"ids": octets(&d.Suites.Suites), "levels": octets(&d.Suites.Levels)})
		},
		"ipmiBoot": func() (err error) { d.Boot, err = readBoot(w); return err },
		"ipmiSensors": func() error {
			return w.Elements(platform.MaxSDRs, func() error {
				var s SensorStatus
				err := w.Object(map[string]func() error{"lun": octetTo(w, &s.ID.LUN), "number": octetTo(w, &s.ID.Number),
					"status": octetTo(w, &s.Status)})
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
			text := func(to *string) func() error { return textTo(w, maxField, to) }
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
				"off":    boolTo(w, &b.Count.Off),
				"resets": textTo(w, maxNumber, &b.Count.Resets),
			}, map[string]func() error{"until": instantTo(w, &b.Count.Until)})
		},
		"clearCMOS":    boolTo(w, &b.More.ClearCMOS),
		"verbosity":    octetTo(w, &b.More.Verbosity),
		"inProgress":   boolTo(w, &b.Held.InProgress),
		"clearing":     octetTo(w, &b.Held.Clearing),
		"acknowledged": octetTo(w, &b.Held.Acknowledged),
		"invalid":      octetTo(w, &b.Held.Invalid),
	})
}

// readLog reads one log, its entries taken from the bound left, which it lessens by them.
func readLog(w *jsonwalk.Walk, left *int) (SavedLog, error) {
	var l SavedLog
	var h LogHistory
	err := w.ObjectWith(map[string]func() error{
		"name":     textTo(w, maxField, &l.Name),
		"captured": intTo(w, &l.Captured),
		"next":     intTo(w, &l.Next),
		"entries": func() error {
			err := w.Elements(*left, func() error {
				var e AppendedEntry
				err := w.ObjectWith(map[string]func() error{
					"id":    intTo(w, &e.ID),
					"entry": textTo(w, maxField, &e.Entry),
					"at":    instantTo(w, &e.At),
				}, map[string]func() error{
					"record": func() (err error) { e.Record, err = record(w); return err },
					"of":     func() (err error) { e.Of, err = alarmEntry(w); return err },
				})
				l.Entries = append(l.Entries, e)
				return err
			})
			*left -= len(l.Entries)
			return err
		},
	}, map[string]func() error{
		"added":    instantTo(w, &h.Added),
		"erased":   instantTo(w, &h.Erased),
		"overflow": boolTo(w, &h.Overflow),
	})
	if h != (LogHistory{}) {
		l.History = &h
	}
	return l, err
}

// alarmEntry reads what an entry says of an alarm.
func alarmEntry(w *jsonwalk.Walk) (*AlarmEntry, error) {
	const maxArgs = 8
	var e AlarmEntry
	return &e, w.ObjectWith(map[string]func() error{
		"alarm":     textTo(w, maxField, &e.Alarm),
		"key":       textTo(w, maxField, &e.Key),
		"entryType": textTo(w, maxField, &e.EntryType),
		"severity":  textTo(w, maxField, &e.Severity),
		"message":   textTo(w, maxField, &e.Message),
	}, map[string]func() error{
		"messageId": textTo(w, maxField, &e.MessageID),
		"messageArgs": func() error {
			return w.Elements(maxArgs, func() error {
				var arg string
				err := textTo(w, maxField, &arg)()
				e.MessageArgs = append(e.MessageArgs, arg)
				return err
			})
		},
		"origin": textTo(w, maxField, &e.Origin),
		"event": func() error {
			v := &platform.LogEvent{}
			e.Event = v
			return w.Object(map[string]func() error{
				"generator":    textTo(w, maxField, &v.Generator),
				"sensorType":   textTo(w, maxField, &v.SensorType),
				"sensorNumber": intTo(w, &v.SensorNumber),
				"eventType":    intTo(w, &v.EventType),
				"direction":    textTo(w, maxField, &v.Direction),
				"data":         textTo(w, maxField, &v.Data),
			})
		},
	})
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

func readAccounts(w *jsonwalk.Walk) ([]SavedAccount, error) {
	var out []SavedAccount
	err := w.Elements(MaxAccounts, func() error {
		a, err := readAccount(w)
		out = append(out, a)
		return err
	})
	return out, err
}

func readAccount(w *jsonwalk.Walk) (SavedAccount, error) {
	var a SavedAccount
	var digest string
	err := w.ObjectWith(map[string]func() error{
		"id":          textTo(w, maxField, &a.ID),
		"userName":    textTo(w, maxField, &a.UserName),
		"roleId":      textTo(w, maxField, &a.RoleID),
		"configured":  boolTo(w, &a.Configured),
		"enabled":     boolTo(w, &a.Enabled),
		"digest":      textTo(w, 2*sha256.Size+2, &digest),
		"failures":    intTo(w, &a.Failures),
		"failed":      instantTo(w, &a.Failed),
		"lockedUntil": instantTo(w, &a.LockedUntil),
	}, map[string]func() error{
		"ipmi": func() error {
			return w.ObjectWith(map[string]func() error{
				"user": func() error {
					err := octetTo(w, &a.User)()
					if err == nil && (a.User < firstUser || a.User > lastUser) {
						err = jsonwalk.ErrShape
					}
					return err
				},
				"hadKey": boolTo(w, &a.HadKey),
			}, map[string]func() error{
				"size":  octetTo(w, &a.Size),
				"noSOL": boolTo(w, &a.NoSOL),
				"level": octetTo(w, &a.Level),
				"access": func() error {
					a.Access = new(uint8)
					return octetTo(w, a.Access)()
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

// textTo and those below it each give the reader of a member into to.
func textTo[T ~string](w *jsonwalk.Walk, most int, to *T) func() error {
	return func() error {
		s, err := w.Text(most)
		*to = T(s)
		return err
	}
}

func intTo(w *jsonwalk.Walk, to *int) func() error {
	return func() (err error) { *to, err = w.Int(maxNumber); return err }
}

func boolTo(w *jsonwalk.Walk, to *bool) func() error {
	return func() (err error) { *to, err = w.Bool(); return err }
}

func instantTo(w *jsonwalk.Walk, to *time.Time) func() error {
	return func() (err error) { *to, err = w.Instant(); return err }
}

func octetTo[T ~uint8](w *jsonwalk.Walk, to *T) func() error {
	return func() error {
		n, err := w.Int(maxNumber)
		if err != nil {
			return err
		}
		if n < 0 || n > math.MaxUint8 {
			return jsonwalk.ErrShape
		}
		*to = T(n)
		return nil
	}
}
