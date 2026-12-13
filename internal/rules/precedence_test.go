// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

func baseFile(t testing.TB) rules.File {
	t.Helper()
	f, err := rules.Embedded("base")
	if err != nil {
		t.Fatalf("the base rule file: %v", err)
	}
	return f
}

const (
	serialA = "{property: A, action: replace, class: serial}"
	memberX = "{property: A, action: keep, members: [X]}"
)

func TestPrecedence(t *testing.T) {
	t.Run("T-SAN-263", func(t *testing.T) {
		const model = `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Model": "RvModel-9000"}`
		roost, err := rules.Parse("acme", []byte(props("{property: Model, action: replace, class: serial}")), rules.Roost)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("a roost replace on a property base keeps is collected", func(t *testing.T) {
			want := []identity.Original{{Class: identity.Serial, Value: "RvModel-9000"}}
			if got := collected(t, setOf(t, baseFile(t), roost), model); !slices.Equal(got, want) {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
		t.Run("without the roost file the property is kept", func(t *testing.T) {
			if got := collected(t, setOf(t, baseFile(t)), model); len(got) != 0 {
				t.Errorf("base alone collected %+v", got)
			}
		})
		// Each later keep rule sits on another rung of the ladder than the base rule that collects the member.
		for name, c := range map[string]struct{ rule, member, value string }{
			"an exact rule over a suffix":    {"BoardSerialNumber", "BoardSerialNumber", "SN-RV-1001"},
			"a suffix over a digit run":      {"Server1", "SysLog.1.Server1", "198.51.100.7"},
			"an exact dotted name":           {"X.Address", "X.Address", "198.51.100.8"},
			"an exact name over a last part": {"Gw.SerialNumber", "Gw.SerialNumber", "SN-RV-1002"},
			"a name written in other case":   {"sysLog.1.server1", "SysLog.1.Server1", "198.51.100.9"},
		} {
			t.Run("a later keep rule does not lower base's: "+name, func(t *testing.T) {
				suffix := ""
				if c.rule == "Server1" {
					suffix = ", suffix: true"
				}
				later := shipped(t, "later", props("{property: "+c.rule+suffix+", action: keep}"))
				body := fmt.Sprintf(`{"%s": "%s"}`, c.member, c.value)
				if got := collected(t, setOf(t, baseFile(t), later), body); len(got) != 1 || got[0].Value != c.value {
					t.Errorf("collected %+v; want %s", got, c.value)
				}
				if got := collected(t, setOf(t, later), body); len(got) != 0 {
					t.Errorf("the later file alone collected %+v", got)
				}
			})
		}
		t.Run("a later keep rule applies where base has no rule", func(t *testing.T) {
			later := shipped(t, "later", props("{property: Description, action: keep}"))
			var kept int
			if _, err := setOf(t, baseFile(t), later).Walk([]byte(`{"Description": "plain text"}`), func(h rules.Hit) {
				if h.Kind == rules.Keep {
					kept++
				}
			}); err != nil || kept != 1 {
				t.Errorf("%d kept, %v; want the one", kept, err)
			}
		})
		t.Run("the earlier of two files' replace answers wins", func(t *testing.T) {
			first := shipped(t, "first", props("{property: Zork, action: replace, class: serial}"))
			second := shipped(t, "second", props("{property: Zork, suffix: true, action: replace, class: name}"))
			want := []identity.Original{{Class: identity.Serial, Value: "zork-0001"}}
			if got := collected(t, setOf(t, first, second), `{"Zork": "zork-0001"}`); !slices.Equal(got, want) {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
	})

	t.Run("T-SAN-264", func(t *testing.T) {
		const gateway = `{"Gateway": {"Value": "192.0.2.1"}}`
		const certificate = `{"@odata.type": "#Certificate.v1_8_0.Certificate", "Subject": {"DisplayString": "rv.cn.example"}}`
		t.Run("a later keep rule on a child does not lower its parent's identifier", func(t *testing.T) {
			for name, c := range map[string]struct {
				child, body string
				want        identity.Original
			}{
				"under a suffix rule": {"Value", gateway, identity.Original{Class: identity.IP, Value: "192.0.2.1"}},
				"under a typed rule": {"DisplayString", certificate,
					identity.Original{Class: identity.Name, Value: "rv.cn.example"}},
			} {
				later := shipped(t, "later", props("{property: "+c.child+", action: keep}"))
				if got := collected(t, setOf(t, baseFile(t), later), c.body); !slices.Equal(got, []identity.Original{c.want}) {
					t.Errorf("%s: %+v, want %+v", name, got, c.want)
				}
			}
		})
		t.Run("the same keep rules in one file take over from the parent, as they always did", func(t *testing.T) {
			own := shipped(t, "own", props("{property: Gate, action: replace, class: ip}", "{property: Value, action: keep}"))
			if got := collected(t, setOf(t, own), `{"Gate": {"Value": "192.0.2.1"}}`); len(got) != 0 {
				t.Errorf("collected %+v; want the child's keep to take over", got)
			}
		})
		t.Run("a later replace on a child takes over from a keep parent, and a keep on a child does not", func(t *testing.T) {
			parent := shipped(t, "parent", props("{property: Gate, action: keep}"))
			child := shipped(t, "child", props("{property: Inner, action: replace, class: serial}"))
			roost, err := rules.Parse("acme", []byte(props("{property: Inner, action: replace, class: serial}")), rules.Roost)
			if err != nil {
				t.Fatal(err)
			}
			want := []identity.Original{{Class: identity.Serial, Value: "inner-0001"}}
			for name, f := range map[string]rules.File{"shipped": child, "roost": roost} {
				if got := collected(t, setOf(t, parent, f), `{"Gate": {"Inner": "inner-0001"}}`); !slices.Equal(got, want) {
					t.Errorf("%s: %+v, want %+v", name, got, want)
				}
			}
			if got := collected(t, setOf(t, parent), `{"Gate": {"Inner": "inner-0001"}}`); len(got) != 0 {
				t.Errorf("the keep parent alone collected %+v", got)
			}
		})
		t.Run("a later members rule does not lower a parent's identifier", func(t *testing.T) {
			later := shipped(t, "later", props("{property: Inner, action: keep, members: [Inner]}"))
			parent := shipped(t, "parent", props("{property: Gate, action: replace, class: serial}"))
			want := []identity.Original{{Class: identity.Serial, Value: "inner-0002"}}
			if got := collected(t, setOf(t, parent, later), `{"Gate": {"Inner": "inner-0002"}}`); !slices.Equal(got, want) {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
		t.Run("a roost replace on a parent leaves base's class on a child base replaces", func(t *testing.T) {
			const body = `{"Oem": {"Acme": {"Password": "abc", "Token": "rvtoken-0001", "HostName": "rvhost.example.test",` +
				` "Extra": "rvextra-0001"}}}`
			for parent, extra := range map[string]identity.Class{"mac": identity.Serial, "name": identity.Name} {
				roost, err := rules.Parse("acme", []byte(props("{property: Acme, action: replace, class: "+parent+"}")),
					rules.Roost)
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]identity.Class{"abc": identity.Secret, "rvtoken-0001": identity.Secret,
					"rvhost.example.test": identity.Name, "rvextra-0001": extra}
				if got := classesOf(t, setOf(t, baseFile(t), roost), body); !maps.Equal(got, want) {
					t.Errorf("under a roost %s parent: %v, want %v", parent, got, want)
				}
			}
		})
		t.Run("a later replace on a child does not take over from an earlier replace parent", func(t *testing.T) {
			parent := shipped(t, "parent", props("{property: Gate, action: replace, class: serial}"))
			child := shipped(t, "child", props("{property: Inner, action: replace, class: name}"))
			want := []identity.Original{{Class: identity.Serial, Value: "inner-0003"}}
			if got := collected(t, setOf(t, parent, child), `{"Gate": {"Inner": "inner-0003"}}`); !slices.Equal(got, want) {
				t.Errorf("%+v, want %+v", got, want)
			}
		})
	})

	t.Run("T-SAN-265", func(t *testing.T) {
		const key = "{property: BoardKey, action: replace, class: secret}"
		first := shipped(t, "first", props(key))
		t.Run("an identical rule in a later file loads", func(t *testing.T) {
			if _, err := rules.New(first, shipped(t, "second", props(key))); err != nil {
				t.Error(err)
			}
		})
		t.Run("a later replace of what an earlier file replaces otherwise is dead; another spelling is not", func(t *testing.T) {
			for name, c := range map[string]struct {
				rule string
				dead bool
			}{
				"another class":     {"{property: boardkey, action: replace, class: name}", true},
				"a typed twin":      {"{property: BoardKey, type: Chassis, action: replace, class: name}", true},
				"explicit defaults": {"{property: BoardKey, action: replace, class: secret, suffix: false}", false},
				"a suffix twin":     {"{property: BoardKey, suffix: true, action: replace, class: name}", false},
				"another property":  {"{property: BoardKey2, action: replace, class: name}", false},
			} {
				_, err := rules.New(first, shipped(t, "later", props(c.rule)))
				if errors.Is(err, rules.ErrDead) != c.dead {
					t.Errorf("%s: %v; dead is %v", name, err, c.dead)
				}
			}
		})
		t.Run("a later replace is dead only where an earlier rule of its type, or of none, replaces", func(t *testing.T) {
			typed := shipped(t, "typed", props("{property: Slot, type: Chassis, action: replace, class: serial}"))
			for rule, dead := range map[string]bool{"{property: Slot, type: Chassis, action: replace, class: name}": true,
				"{property: Slot, type: Manager, action: replace, class: name}": false,
				"{property: Slot, action: replace, class: name}":                false} {
				if _, err := rules.New(typed, shipped(t, "later", props(rule))); errors.Is(err, rules.ErrDead) != dead {
					t.Errorf("%s: %v; dead is %v", rule, err, dead)
				}
			}
		})
		t.Run("a later replace with other options than the earlier file's is dead", func(t *testing.T) {
			host := shipped(t, "host", props("{property: Site, action: replace, class: name}"))
			for rule, dead := range map[string]bool{"{property: Site, action: replace, class: name, domain: true}": true,
				"{property: Site, action: replace, class: name, domain: false}": false} {
				if _, err := rules.New(host, shipped(t, "later", props(rule))); errors.Is(err, rules.ErrDead) != dead {
					t.Errorf("%s: %v; dead is %v", rule, err, dead)
				}
			}
		})
		t.Run("a later replace of base's spelling, as another class, loads and is reported covered", func(t *testing.T) {
			later := shipped(t, "acme", props("{property: SerialNumber, action: replace, class: name}"))
			s, err := rules.New(baseFile(t), later)
			if err != nil {
				t.Fatalf("%v", err)
			}
			if got := s.Covered(); !slices.Equal(got, []string{"acme"}) {
				t.Errorf("Covered = %q, want acme alone", got)
			}
			same := shipped(t, "acme", props("{property: SerialNumber, action: replace, class: serial}"))
			s, err = rules.New(baseFile(t), same)
			if err != nil || len(s.Covered()) != 0 {
				t.Errorf("the same rule as base's: %v, covered %q; want it loaded and none covered", err, s.Covered())
			}
		})
		t.Run("a later replace of what a file other than base replaces is still refused naming its file", func(t *testing.T) {
			first := shipped(t, "first", props("{property: BoardKey, action: replace, class: secret}"))
			later := shipped(t, "acme", props("{property: BoardKey, action: replace, class: name}"))
			_, err := rules.New(baseFile(t), first, later)
			if !errors.Is(err, rules.ErrDead) || !strings.Contains(err.Error(), "acme") {
				t.Errorf("%v", err)
			}
		})
		t.Run("two rules of one key in a file that differ are refused; identical ones load", func(t *testing.T) {
			for name, c := range map[string]struct {
				rules string
				want  error
			}{
				"another class":  {props(serialA, "{property: a, action: replace, class: name}"), rules.ErrConflict},
				"another action": {props("{property: A, action: keep}", "{property: A, action: review}"), rules.ErrConflict},
				"another option": {props("{property: A, action: replace, class: name}",
					"{property: A, action: replace, class: name, domain: true}"), rules.ErrConflict},
				"other members": {props("{property: A, action: keep, members: [X, Y]}",
					"{property: A, action: keep, members: [x, Y]}"),
					rules.ErrConflict},
				"a typed and an untyped": {props("{property: A, action: keep}", "{property: A, type: T, action: review}"), nil},
				"a suffix and an exact one": {props("{property: A, action: keep}",
					"{property: A, suffix: true, action: review}"), nil},
				"identical rules":   {props(serialA, "{property: a, action: replace, class: serial}"), nil},
				"identical members": {props(memberX, memberX), nil},
			} {
				f := shipped(t, "acme", c.rules)
				_, err := rules.New(f)
				refused := c.want != nil && (!errors.Is(err, c.want) || !strings.Contains(err.Error(), "acme"))
				if refused || c.want == nil && err != nil {
					t.Errorf("%s: %v, want %v", name, err, c.want)
				}
			}
		})
	})
}
