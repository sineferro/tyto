// SPDX-License-Identifier: BSD-3-Clause

package fake

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

type (
	alarmBody struct {
		Name string `json:"name"`
	}
	enableBody struct {
		Name    string `json:"name"`
		All     bool   `json:"all"`
		Enabled *bool  `json:"enabled"`
	}
	limitBody struct {
		Signal string  `json:"signal"`
		Limit  string  `json:"limit"`
		Number *string `json:"number"`
	}
)

// Alarms are those of Config and those that were set. One stands by each key for which a test Set its statekey.Alarm: the node
// judges none itself.
func (n *Node) Alarms(ctx context.Context) ([]bodies.Alarm, error) {
	return call(ctx, n, func() ([]bodies.Alarm, error) {
		if n.cfg.Bare || n.cfg.Old {
			return nil, &nodeapi.Refusal{Status: 404}
		}
		out := []bodies.Alarm{}
		for _, a := range n.cfg.Alarms {
			is := bodies.Alarm{Name: a.Name, AlarmRule: a.AlarmRule, Of: bodies.AlarmOfPlatform}
			if set, changed := n.setAlarm(a.Name); changed {
				is.AlarmRule, is.Changed = set, true
			}
			out = append(out, n.asRead(is))
		}
		for key := range n.state {
			if k := statekey.Key(key); k.Class() == statekey.AlarmSetKey && n.platformAlarm(k.Owner()) == nil {
				set, _ := n.setAlarm(k.Owner())
				out = append(out, n.asRead(bodies.Alarm{Name: k.Owner(), AlarmRule: set, Of: bodies.AlarmOfOperator}))
			}
		}
		for name := range n.cfg.Limits {
			l, changed := n.threshold(name)
			out = append(out, n.asPassed(bodies.Alarm{Name: name, Of: bodies.AlarmOfSensor, Limit: &l, Changed: changed,
				AlarmRule: bodies.AlarmRule{When: bodies.AlarmCause{Past: name}, Enabled: new(true)}}))
		}
		slices.SortFunc(out, func(a, b bodies.Alarm) int { return strings.Compare(a.Name, b.Name) })
		return out, nil
	})
}

// asRead is a with the parts by which it stands, and saying whether it is on.
func (n *Node) asRead(a bodies.Alarm) bodies.Alarm {
	a.Enabled, a.Parts = new(isOn(a.AlarmRule)), []bodies.AlarmPart{}
	for key, v := range n.state {
		k := statekey.Key(key)
		if k.Class() != statekey.AlarmKey || k.Owner() != a.Name {
			continue
		}
		p := standing(k.Name(), v)
		p.Worsens = worsens(a.AlarmRule, p.Key)
		a.Parts = append(a.Parts, p)
	}
	slices.SortFunc(a.Parts, func(a, b bodies.AlarmPart) int { return strings.Compare(a.Key, b.Key) })
	return a
}

// worsens is what has a worse health while an alarm of the rule stands by key, "" for nothing.
func worsens(r bodies.AlarmRule, key string) string {
	if r.Health == nil {
		return ""
	}
	a := platform.Alarm{When: platform.AlarmCause(r.When), Health: &platform.AlarmHealth{Of: r.Health.Of, Is: r.Health.Is}}
	return a.Worsens(statekey.Key(key))
}

// asPassed is a, a limit, with its one part.
func (n *Node) asPassed(a bodies.Alarm) bodies.Alarm {
	key := limitKey(a.Name)
	p := bodies.AlarmPart{Key: key}
	if v, passed := n.state[key]; passed {
		p = standing(key, v)
	}
	a.Parts = []bodies.AlarmPart{p}
	return a
}

// threshold is the limit of a name as it is now, and whether it was changed.
func (n *Node) threshold(name string) (bodies.AlarmLimit, bool) {
	l := n.cfg.Limits[name]
	of, limit, _ := statekey.CutLimit(name)
	first := l
	if v, given := n.state[statekey.LimitNumber(of, limit).String()]; given && v.Text != l.Number {
		l.Number, l.Metal = v.Text, l.Number
	}
	if v, given := n.state[statekey.LimitHysteresis(of, statekey.HysteresisOf(limit)).String()]; given {
		l.Hysteresis = v.Text
	}
	return l, l != first
}

// limitsOf are the limits that b names, by itself or by their hysteresis, or all of its signal.
func (n *Node) limitsOf(b limitBody) (names []string) {
	for name := range n.cfg.Limits {
		of, limit, _ := statekey.CutLimit(name)
		if of == b.Signal && (b.Limit == "" || b.Limit == limit || b.Limit == statekey.HysteresisOf(limit)) {
			names = append(names, name)
		}
	}
	return names
}

// limitsSet refuses what has no such limit or is no number. It holds no limit to the order of the others.
func (n *Node) limitsSet(b limitBody) answer {
	if _, _, ok := signal.Number(*b.Number); !ok || len(n.limitsOf(b)) == 0 {
		return invalid
	}
	n.put(statekey.Quantity(b.Signal+"."+b.Limit).String(), nodeapi.Value{Text: *b.Number})
	n.markLimits(b.Signal)
	return done
}

func (n *Node) limitsClear(b limitBody) answer {
	names := n.limitsOf(b)
	if len(names) == 0 {
		return invalid
	}
	for _, name := range names {
		of, limit, _ := statekey.CutLimit(name)
		if b.Limit == "" || b.Limit == limit {
			n.put(statekey.LimitNumber(of, limit).String(), nodeapi.Value{Text: n.cfg.Limits[name].Number})
		}
		if b.Limit != limit {
			n.remove(statekey.LimitHysteresis(of, statekey.HysteresisOf(limit)).String())
		}
	}
	n.markLimits(b.Signal)
	return done
}

// markLimits has the node hold the first number of each limit of a signal that is another now, and no other.
func (n *Node) markLimits(of string) {
	for _, name := range n.limitsOf(limitBody{Signal: of}) {
		_, limit, _ := statekey.CutLimit(name)
		key := statekey.MetalLimit(of, limit).String()
		if _, changed := n.threshold(name); changed {
			n.put(key, nodeapi.Value{Text: n.cfg.Limits[name].Number})
		} else {
			n.remove(key)
		}
	}
}

func limitKey(name string) string {
	at := strings.LastIndexByte(name, '.')
	return statekey.Limit(name[:at], name[at+1:]).String()
}

// standing is the part of the key that v says it stands by.
func standing(key string, v nodeapi.Value) bodies.AlarmPart {
	p := bodies.AlarmPart{Key: key, Stands: true}
	if since, value, ok := statekey.Since(v.Text); ok {
		p.Since = &since
		if value != "" {
			p.Value = &value
		}
	}
	return p
}

func isOn(r bodies.AlarmRule) bool { return r.Enabled == nil || *r.Enabled }

func (n *Node) platformAlarm(name string) *bodies.SetAlarm {
	i := slices.IndexFunc(n.cfg.Alarms, func(a bodies.SetAlarm) bool { return a.Name == name })
	if i < 0 {
		return nil
	}
	return &n.cfg.Alarms[i]
}

func (n *Node) setAlarm(name string) (r bodies.AlarmRule, is bool) {
	v, is := n.state[statekey.AlarmSet(name).String()]
	return r, is && json.Unmarshal([]byte(v.Text), &r) == nil
}

// alarm is the rule of a name as it is now.
func (n *Node) alarm(name string) (bodies.AlarmRule, bool) {
	if set, is := n.setAlarm(name); is {
		return set, true
	}
	if own := n.platformAlarm(name); own != nil {
		return own.AlarmRule, true
	}
	return bodies.AlarmRule{}, false
}

func alarmText(r bodies.AlarmRule) string {
	r.Enabled = new(isOn(r))
	text, _ := json.Marshal(r)
	return string(text)
}

// giveAlarm has the node hold r as the alarm of a name, or nothing where that is the platform's own. What stood by it is over.
func (n *Node) giveAlarm(name string, r bodies.AlarmRule) {
	n.withdraw(name)
	key := statekey.AlarmSet(name).String()
	if own := n.platformAlarm(name); own != nil && alarmText(own.AlarmRule) == alarmText(r) {
		n.remove(key)
		return
	}
	n.put(key, nodeapi.Value{Text: alarmText(r)})
}

func (n *Node) withdraw(name string) {
	var over []string
	for key := range n.state {
		if k := statekey.Key(key); k.Class() == statekey.AlarmKey && k.Owner() == name {
			over = append(over, key)
		}
	}
	slices.Sort(over)
	for _, key := range over {
		n.remove(key)
	}
}

func alarmShaped(b bodies.SetAlarm) bool {
	return b.Name != "" && (b.When.Past == "") != (b.When.Key == "")
}

// alarmsSet refuses what no machine can have by the name and the effects alone: it has no hardware to hold the rest to.
func (n *Node) alarmsSet(b bodies.SetAlarm) answer {
	if !platform.IsAlarmName(b.Name) || b.Health == nil && b.Log == nil && len(b.Set) == 0 {
		return invalid
	}
	if is, there := n.alarm(b.Name); !there || alarmText(is) != alarmText(b.AlarmRule) {
		n.giveAlarm(b.Name, b.AlarmRule)
	}
	return done
}

func (n *Node) alarmsClear(b alarmBody) answer {
	if _, there := n.alarm(b.Name); !there {
		return invalid
	}
	if _, set := n.setAlarm(b.Name); set {
		n.withdraw(b.Name)
		n.remove(statekey.AlarmSet(b.Name).String())
	}
	return done
}

func (b enableBody) shaped() bool { return b.Enabled != nil && (b.Name != "") != b.All }

func (n *Node) alarmsEnable(b enableBody) answer {
	names := []string{b.Name}
	if b.All {
		names = nil
		for _, a := range n.cfg.Alarms {
			names = append(names, a.Name)
		}
		for key := range n.state {
			if k := statekey.Key(key); k.Class() == statekey.AlarmSetKey {
				names = append(names, k.Owner())
			}
		}
		slices.Sort(names)
	}
	for _, name := range slices.Compact(names) {
		r, there := n.alarm(name)
		if !there {
			return invalid
		}
		if isOn(r) != *b.Enabled {
			r.Enabled = b.Enabled
			n.giveAlarm(name, r)
		}
	}
	return done
}
