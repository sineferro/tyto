// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

// scIPMI is a scenario that needs IPMI whose steps are a read that saves tag and the ipmi steps given, each the members
// within its braces.
func scIPMI(steps ...string) string {
	out := scHead + "needs: [ipmi]\nroles: [m]\nwith: {h: \"41\", long: 1, l: [a], yes: true, none: null, odd: \"4\"}\nsteps:\n" +
		"  - {request: {login: admin, method: GET, path: /redfish/v1, save: [{name: tag, at: /Id}]}}\n"
	for _, s := range steps {
		out += "  - ipmi: {" + s + "}\n"
	}
	return out
}

// scIPMIExpect is scIPMI of one command with the expect given.
func scIPMIExpect(e string) string { return scIPMI("login: admin, netFn: 6, command: 1, expect: " + e) }

const (
	scGetID   = "netFn: 0x06, command: 0x01"
	inStep    = bad + "step 1: "
	noHex     = inStep + "bytes that are not a text of hexadecimal digits, two for each"
	noLogin   = inStep + "an ipmi command of no login, or of one that is neither admin nor a user and a password"
	overLogin = inStep + "a login over its limits"
	noNetFn   = inStep + "a netFn that no request has: it is even, and 0x00 to 0x3e"
	noCommand = inStep + "a command outside 0x00 to 0xff"
	noSuite   = inStep + "a cipher suite tyto does not serve"
	noOffset  = inStep + "an offset that is no whole number from 0 to 511"
	pastEnd   = inStep + "a test of bytes past the end of the answer"
	noByteOp  = inStep + "a test that bytes do not have"
	noSave    = inStep + "a save that is not of bytes the answer of an ipmi command can hold"
	badMask   = inStep + "a mask of another length than the bytes it is for"
	alone     = inStep + "a login expected to be refused beside a command or another check"
	saveEnd   = inStep + "a save of bytes past the end of the answer"
	badFill   = inStep + "a placeholder in bytes whose value is not a text of hexadecimal digits, two for each"
	notIPMI   = bad + "a code, a length or a login of an answer that is not an ipmi command's"
	foreign   = inStep + "a check that the answer of an ipmi command has nothing for"
)

// numberAt is the refusal of a number of the first step's command at key, as every number of a roost is held.
func numberAt(key string) string {
	return bad + "/steps/1/ipmi/" + key + ": " + yamlread.ErrNumber.Error()
}

// scIPMIRefusals are the steps over IPMI that a check refuses, each by its step.
var scIPMIRefusals = []scRow{
	{"a command with no need of IPMI", strings.Replace(scIPMI("login: admin, "+scGetID), "[ipmi]", "[sensors]", 1),
		inStep + "an ipmi command in a scenario that does not need ipmi"},
	{"a command of no login", scIPMI(scGetID), noLogin},
	{"a login that is another word", scIPMI("login: HUNTER2, " + scGetID), noLogin},
	{"a login with a member more", scIPMI("login: {user: a, password: b, HUNTER2: c}, " + scGetID), noLogin},
	{"a login of no password", scIPMI("login: {user: HUNTER2, password: \"\"}, " + scGetID), noLogin},
	{"a user of 17 bytes", scIPMI("login: {user: " + strings.Repeat("u", 17) + ", password: b}, " + scGetID), overLogin},
	{"a password of 21 bytes", scIPMI("login: {user: a, password: " + strings.Repeat("p", 21) + "}, " + scGetID), overLogin},
	{"a user of an unknown parameter", scIPMI("login: {user: \"{HUNTER2}\", password: b}, " + scGetID),
		inStep + "a placeholder outside the closed set"},
	{"a level there is not", scIPMI("login: admin, level: oem, " + scGetID),
		inStep + "a level that is none of callback, user, operator and administrator"},
	{"a suite tyto lacks", scIPMI("login: admin, suite: 4, " + scGetID), noSuite},
	{"a suite past a byte", scIPMI("login: admin, suite: 273, " + scGetID), noSuite},
	{"no netFn", scIPMI("login: admin, command: 1"), noNetFn},
	{"the netFn of an answer", scIPMI("login: admin, netFn: 0x07, command: 1"), noNetFn},
	{"a netFn past six bits", scIPMI("login: admin, netFn: 0x40, command: 1"), noNetFn},
	{"a netFn past a byte", scIPMI("login: admin, netFn: 0x106, command: 1"), noNetFn},
	{"no command", scIPMI("login: admin, netFn: 6"), noCommand},
	{"a command past a byte", scIPMI("login: admin, netFn: 6, command: 0x100"), noCommand},
	{"a command below none", scIPMI("login: admin, netFn: 6, command: -1"), numberAt("command")},
	{"data of 513 bytes", scIPMI("login: admin, " + scGetID + ", data: \"" + strings.Repeat("00", 513) + "\""),
		inStep + "data over 512 bytes"},
	{"data of half a byte", scIPMI("login: admin, " + scGetID + ", data: \"abc\""), noHex},
	{"data of other text", scIPMI("login: admin, " + scGetID + ", data: HUNTER2x"), noHex},
	{"data that is a number", scIPMI("login: admin, " + scGetID + ", data: 10"), noHex},
	{"data that is a list", scIPMI("login: admin, " + scGetID + ", data: [1, 2]"), noHex},
	{"data of no bytes", scIPMI("login: admin, " + scGetID + ", data: \"\""), noHex},
	{"data of an unknown parameter", scIPMI("login: admin, " + scGetID + ", data: \"{HUNTER2}\""),
		inStep + "a placeholder outside the closed set"},
	{"data of a parameter that is a number", scIPMI("login: admin, " + scGetID + ", data: \"{long}\""), badFill},
	{"data of a parameter that is a truth value", scIPMI("login: admin, " + scGetID + ", data: \"00{yes}\""), badFill},
	{"data of a parameter that is null", scIPMI("login: admin, " + scGetID + ", data: \"{none}\""), badFill},
	{"data of a parameter that is no whole bytes", scIPMI("login: admin, " + scGetID + ", data: \"{odd}{odd}\""), badFill},
	{"data of a role", scIPMI("login: admin, " + scGetID + ", data: \"{m}\""), badFill},
	{"data of a list", scIPMI("login: admin, " + scGetID + ", data: \"{l}\""),
		inStep + "a list parameter in the middle of a text"},
	{"data of a parameter that one machine has as a number", strings.Replace(scIPMI("login: admin, "+scGetID+", data: \"{h}\""),
		"steps:", "machines: {m1: {with: {h: 41}}}\nsteps:", 1), badFill},
	{"a byte of a parameter that is a number", scIPMIExpect("{at: {0: \"{long}\"}}"), badFill},
	{"a suite in octal", scIPMI("login: admin, suite: 021, " + scGetID), numberAt("suite")},
	{"a netFn in octal", scIPMI("login: admin, netFn: 0o6, command: 1"), numberAt("netFn")},
	{"a command with a leading zero", scIPMI("login: admin, netFn: 6, command: 010"), numberAt("command")},
	{"a command with a leading zero that no octal has", scIPMI("login: admin, netFn: 6, command: 08"), numberAt("command")},
	{"a command in binary", scIPMI("login: admin, netFn: 6, command: 0b10"), numberAt("command")},
	{"a command with an underscore", scIPMI("login: admin, netFn: 6, command: 1_0"), numberAt("command")},
	{"a command with a sign", scIPMI("login: admin, netFn: 6, command: +6"), numberAt("command")},
	{"a command after 0X", scIPMI("login: admin, netFn: 6, command: 0X10"), numberAt("command")},
	{"a command that is no whole number", scIPMI("login: admin, netFn: 6, command: 1.0"), numberAt("command")},
	{"a command past what an int holds", scIPMI("login: admin, netFn: 6, command: 99999999999999999999"), noCommand},
	{"a command that is a text", scIPMI("login: admin, netFn: 6, command: \"6\""), "has a value of the wrong type"},
	{"a code with a leading zero", scIPMIExpect("{code: 00}"), numberAt("expect/code")},
	{"a length with a leading zero", scIPMIExpect("{length: 010}"), numberAt("expect/length")},
	{"a save of a length with a leading zero", scIPMI("login: admin, " + scGetID + ", save: [{name: a, at: 0, length: 01}]"),
		numberAt("save/0/length")},
	{"a save at the end of the length expected", scIPMI("login: admin, " + scGetID +
		", expect: {length: 2}, save: [{name: a, at: 2}]"), saveEnd},
	{"a save past the end of the length expected", scIPMI("login: admin, " + scGetID +
		", expect: {length: 2}, save: [{name: a, at: 1, length: 2}]"), saveEnd},
	{"an expect of no checks", scIPMIExpect("{}"), inStep + "an expect of no checks, or more than allowed"},
	{"an expect of 65 tests", scIPMIExpect("{at: {" + scOffsets(65) + "}}"),
		inStep + "an expect of no checks, or more than allowed"},
	{"a code past a byte", scIPMIExpect("{code: 256}"), inStep + "a completion code outside 0x00 to 0xff"},
	{"a length past the most", scIPMIExpect("{length: 513}"), inStep + "a length outside 0 to 512"},
	{"an outcome", scIPMIExpect("{outcome: ok}"), foreign},
	{"a status", scIPMIExpect("{status: 200}"), foreign},
	{"an exit", scIPMIExpect("{exit: 0}"), foreign},
	{"headers", scIPMIExpect("{headers: {ETag: a}}"), foreign},
	{"a capture check", scIPMIExpect("{captured: {json: true}}"), foreign},
	{"an excluded text", scIPMIExpect("{excludes: [a]}"), foreign},
	{"a contained text", scIPMIExpect("{contains: [a]}"), foreign},
	{"a golden", scIPMIExpect("{golden: g}"), foreign},
	{"an offset that is a pointer", scIPMIExpect("{at: {/HUNTER2: \"00\"}}"), noOffset},
	{"an offset not written as decimal writes it", scIPMIExpect("{at: {\"01\": \"00\"}}"), noOffset},
	{"an offset below none", scIPMIExpect("{at: {-1: \"00\"}}"), noOffset},
	{"an offset past the most", scIPMIExpect("{at: {512: \"00\"}}"), noOffset},
	{"bytes that end past the most", scIPMIExpect("{at: {511: \"0000\"}}"), pastEnd},
	{"an offset past the length expected", scIPMIExpect("{length: 2, at: {2: \"00\"}}"), pastEnd},
	{"a saved value past the length expected", scIPMIExpect("{length: 2, at: {2: {same: tag}}}"), pastEnd},
	{"one of some values past the length expected", scIPMIExpect("{length: 2, at: {1: {oneOf: [\"00\", \"0000\"]}}}"), pastEnd},
	{"a byte that is a number", scIPMIExpect("{at: {0: 10}}"), noHex},
	{"a byte that is null", scIPMIExpect("{at: {0: null}}"), noByteOp},
	{"a byte that is a row of the status", scIPMIExpect("{at: {0: {source: HUNTER2}}}"), noHex},
	{"a list test", scIPMIExpect("{at: {0: {has: \"00\"}}}"), noByteOp},
	{"a oneOf of none", scIPMIExpect("{at: {0: {oneOf: []}}}"), inStep + "a oneOf of no values, or of more than allowed"},
	{"a oneOf with a value that is no bytes", scIPMIExpect("{at: {0: {oneOf: [\"00\", HUNTER2]}}}"), noHex},
	{"a same of nothing saved", scIPMIExpect("{at: {0: {same: HUNTER2}}}"),
		inStep + "a same of a name saved by no earlier step"},
	{"a mask that is no bytes", scIPMIExpect("{at: {0: {mask: HUNTER2, equal: \"00\"}}}"), noHex},
	{"a mask that is a number", scIPMIExpect("{at: {0: {mask: 10, equal: \"00\"}}}"), noHex},
	{"a mask longer than its bytes", scIPMIExpect("{at: {0: {mask: \"0101\", equal: \"00\"}}}"), badMask},
	{"a mask shorter than its bytes, some a parameter's", scIPMIExpect("{at: {0: {mask: \"01\", not: \"0000{h}\"}}}"), badMask},
	{"a mask of one value of some", scIPMIExpect("{at: {0: {oneOf: [\"00\", \"0000\"], mask: \"01\"}}}"), badMask},
	{"a save of a header", scIPMI("login: admin, " + scGetID + ", save: [{name: a, header: ETag}]"), noSave},
	{"a save of the answer whole", scIPMI("login: admin, " + scGetID + ", save: [{name: a, answer: true}]"), noSave},
	{"a save at a pointer", scIPMI("login: admin, " + scGetID + ", save: [{name: a, at: /Id}]"), noSave},
	{"a save of no bytes", scIPMI("login: admin, " + scGetID + ", save: [{name: a, at: 0, length: 0}]"), noSave},
	{"a save past the most", scIPMI("login: admin, " + scGetID + ", save: [{name: a, at: 511, length: 2}]"), noSave},
	{"a save under a name taken", scIPMI("login: admin, " + scGetID + ", save: [{name: tag, at: 0}]"),
		inStep + "a saved name that is no name, or taken, or more names than allowed"},
	{"a login expected to hold", scIPMI("login: admin, expect: {login: HUNTER2}"),
		inStep + "a login expected to be other than refused"},
	{"a login refused beside a netFn", scIPMI("login: admin, netFn: 6, expect: {login: refused}"), alone},
	{"a login refused beside a command", scIPMI("login: admin, command: 1, expect: {login: refused}"), alone},
	{"a login refused beside data", scIPMI("login: admin, data: \"00\", expect: {login: refused}"), alone},
	{"a login refused beside a save", scIPMI("login: admin, save: [{name: a, at: 0}], expect: {login: refused}"), alone},
	{"a login refused beside a code", scIPMI("login: admin, expect: {login: refused, code: 0}"), alone},
	{"a login refused beside a length", scIPMI("login: admin, expect: {login: refused, length: 0}"), alone},
	{"a login refused beside a byte", scIPMI("login: admin, expect: {login: refused, at: {0: \"00\"}}"), alone},
	{"a login refused beside a status", scIPMI("login: admin, expect: {login: refused, status: 401}"), alone},
	{"a command beside another kind", strings.Replace(scIPMI("login: admin, "+scGetID), "  - ipmi:",
		"  - bundle: {bundle: b}\n    ipmi:", 1), inStep + "a step of no kind, or of more than one"},
	{"a wait for a command and a request", scIPMIWait("request: "+scRead+", ipmi: {login: admin, "+scGetID+"}", "{code: 0}"),
		inStep + "a wait of an ipmi command and of something else"},
	{"a wait for a command and the status", scIPMIWait("operatorStatus: true, ipmi: {login: admin, "+scGetID+"}", "{code: 0}"),
		inStep + "a wait of an ipmi command and of something else"},
	{"a wait for a command with an expect of its own",
		scIPMIWait("ipmi: {login: admin, "+scGetID+", expect: {code: 0}}", "{code: 0}"),
		inStep + "a wait's ipmi command with an expect or a save of its own"},
	{"a wait for a command that saves", scIPMIWait("ipmi: {login: admin, "+scGetID+", save: [{name: a, at: 0}]}", "{code: 0}"),
		inStep + "a wait's ipmi command with an expect or a save of its own"},
	{"a wait for a command that is none", scIPMIWait("ipmi: {login: admin, netFn: 7, command: 1}", "{code: 0}"), noNetFn},
	{"a wait for a command held to a status", scIPMIWait("ipmi: {login: admin, "+scGetID+"}", "{status: 200}"), foreign},
	{"a wait for a login refused", scIPMIWait("ipmi: {login: admin, "+scGetID+"}", "{login: refused}"), foreign},
	{"a require of a command", strings.Replace(scIPMI(), "steps:\n", "require:\n  - {wait: {polls: 1, ipmi: {login: admin, "+
		scGetID+"}, expect: {code: 0}}}\nsteps:\n", 1), bad + "a require that is not one read of a path, judged once"},
	{"a code of a Redfish answer", scExpect("{code: 0}"), notIPMI},
	{"a length of a client's answer", scClient("{auth: basic, args: [root], expect: {length: 0}}"), notIPMI},
	{"a login of an operator status", scWait("{operatorStatus: true, polls: 1, expect: {login: refused}}"), notIPMI},
	{"a mask of a Redfish value", scExpect("{at: {/Id: {mask: \"01\", equal: \"01\"}}}"),
		bad + "a mask of a value that is not bytes"},
	{"a save of a length of a Redfish answer",
		scReq("{method: GET, path: /redfish/v1, save: [{name: a, at: /Id, length: 1}]}"),
		bad + "a save of a length of an answer that is not an ipmi command's"},
	{"a mask beside no test", scIPMIExpect("{at: {0: {mask: \"01\", HUNTER2: \"00\"}}}"), "has a value of the wrong type"},
	{"a mask beside two tests", scIPMIExpect("{at: {0: {mask: \"01\", equal: \"00\", not: \"01\"}}}"),
		"has a value of the wrong type"},
	{"a key a step does not have", scIPMI("login: admin, HUNTER2: 1, " + scGetID), "has an unknown field"},
}

// scIPMIAccepted are steps over IPMI that read, at the edges of those refused.
var scIPMIAccepted = []scRow{
	{"a command of the least", scIPMI("login: admin, " + scGetID), ""},
	{"a command of the numbers at their edges", scIPMI("login: admin, netFn: 0, command: 0",
		"login: {user: "+strings.Repeat("u", 16)+", password: "+strings.Repeat("p", 20)+"}, level: callback, suite: 0, "+
			"netFn: 0x3e, command: 0xff, data: \""+strings.Repeat("Ab", 512)+"\", expect: {code: 0xff, length: 512, "+
			"at: {511: \"00\", 0: \""+strings.Repeat("00", 512)+"\"}}, save: [{name: a, at: 511, length: 1}, {name: b, at: 0}]"),
		""},
	{"64 tests", scIPMIExpect("{at: {" + scOffsets(64) + "}}"), ""},
	{"a save to the end of the length expected", scIPMI("login: admin, " + scGetID +
		", expect: {length: 2}, save: [{name: a, at: 1}, {name: b, at: 0, length: 2}]"), ""},
	{"numbers that no machine uses in bytes", strings.Replace(scIPMI("login: admin, "+scGetID+", data: \"{h}\""), "steps:",
		"machines: {m1: {with: {long: 2}}, m2: {with: {h: \"42\"}}}\nsteps:", 1), ""},
	{"an answer of no data", scIPMIExpect("{length: 0}"), ""},
	{"every test of bytes, with placeholders", scIPMI("login: {user: \"{h}\", password: \"{$tag}\"}, " + scGetID +
		", data: \"{$tag}00{h}\", expect: {at: {0: {not: \"{h}\"}, 1: {oneOf: [\"00\", \"{$tag}\"]}, 2: {same: tag}, " +
		"3: {mask: \"0f0f\", equal: \"{h}00\"}, 5: {same: tag, mask: \"01\"}}}"), ""},
	{"a login refused", scIPMI("login: {user: a, password: b}, level: user, suite: 3, expect: {login: refused}"), ""},
	{"a named check", strings.Replace(scIPMIExpect("ok"), "steps:", "checks: {ok: {code: 0}}\nsteps:", 1), ""},
	{"a wait for a command, by a named check", strings.Replace(scIPMIWait("ipmi: {login: admin, "+scGetID+"}", "ok"), "steps:",
		"checks: {ok: {at: {0: \"00\"}}}\nsteps:", 1), ""},
}

func init() {
	scRefusals = append(scRefusals, scIPMIRefusals...)
	scAccepted = append(scAccepted, scIPMIAccepted...)
}

func scIPMIWait(of, expect string) string {
	return strings.Replace(scIPMI(""), "ipmi: {}", "wait: {polls: 1, "+of+", expect: "+expect+"}", 1)
}

// scOffsets are n tests of a byte, each at an offset of its own.
func scOffsets(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%d: \"00\"", i)
	}
	return strings.Join(out, ", ")
}

var stepPlace = regexp.MustCompile(`(` + bad + `)step [0-9]+: `)

// numberPlace is the place of a refusal of a number, which may be any of the file's.
var numberPlace = regexp.MustCompile(`^(` + bad + `)/[A-Za-z0-9/]+: (` + yamlread.ErrNumber.Error() + `)$`)

// unplaced is a refusal without the index of its step, or the place of its number.
func unplaced(why string) string {
	return numberPlace.ReplaceAllString(stepPlace.ReplaceAllString(why, "$1"), "$1$2")
}

func TestScenarioIPMI(t *testing.T) {
	t.Run("a step reads as it is written", func(t *testing.T) {
		s, err := roost.ReadScenario([]byte(scIPMI("login: {user: a, password: b}, level: operator, suite: 3, "+
			"netFn: 0x0a, command: 0x43, data: \"00ff\", expect: {code: 0xc9, length: 3, "+
			"at: {1: {mask: \"08\", not: \"08\"}}}, "+
			"save: [{name: next, at: 0, length: 2}]", "login: admin, "+scGetID)))
		if err != nil {
			t.Fatalf("ReadScenario = %v", err)
		}
		i := s.Steps[1].IPMI
		suite, served := i.Cipher()
		if i.Login.Login != (roost.Login{User: "a", Password: "b"}) || i.Privilege() != ipmi.PrivilegeOperator || !served ||
			suite.ID != 3 || *i.NetFn != 0x0a || *i.Command != 0x43 || i.Data.V != "00ff" {
			t.Errorf("the command read as %+v", i)
		}
		if e := i.Expect; *e.Code != 0xc9 || *e.Length != 3 || e.At["1"].Op != "not" || e.At["1"].Mask != "08" ||
			e.At["1"].Value.V != "08" {
			t.Errorf("the expect read as %+v", e)
		}
		if v := i.Save; len(v) != 1 || v[0].Name != "next" || v[0].At != "0" || *v[0].Length != 2 {
			t.Errorf("the save read as %+v", v)
		}
		i = s.Steps[2].IPMI
		if suite, _ := i.Cipher(); !i.Login.Admin || i.Privilege() != ipmi.PrivilegeAdministrator || suite.ID != 17 {
			t.Errorf("what a step leaves out is login %+v, level %d, suite %d; want admin at 4 under 17", i.Login,
				i.Privilege(), suite.ID)
		}
	})
	t.Run("the check of the roost names the file and the step", func(t *testing.T) {
		for _, c := range scIPMIRefusals {
			want := "roost: scenarios/s1.yaml " + c.why
			if err := checks(scRoost(t, map[string]string{"s1.yaml": c.body})); fmt.Sprint(err) != want {
				t.Errorf("%s: Check = %v, want %q", c.name, err, want)
			}
		}
	})
}

// A tree whose set serves IPMI meets the need, and one whose set does not leaves the scenario unrun: only the tree that
// runs it has its bundle judged.
func TestCheckScenariosNeedingIPMI(t *testing.T) {
	body := strings.Replace(scIPMI("login: admin, "+scGetID), "roles: [m]", "start: {bundle: HUNTER2}", 1)
	for _, serves := range []bool{true, false} {
		dir := scRoost(t, map[string]string{"s1.yaml": body})
		if serves {
			file := filepath.Join(dir, "platforms", "p1", filepath.FromSlash(setAt))
			set, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, append(set, "ipmi: {}\n"...), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := checks(dir); errors.Is(err, roost.ErrNoBundle) != serves || !serves && err != nil {
			t.Errorf("with IPMI %v, Check = %v, want the scenario run, and its bundle refused, only with it", serves, err)
		}
	}
}

func TestFillBytes(t *testing.T) {
	lookup := func(name string) ([]byte, bool) {
		b, ok := map[string][]byte{"hex": []byte(`"0aF0"`), "number": []byte("12"), "half": []byte(`"a"`),
			"list": []byte(`["0a"]`), "truth": []byte("true"), "text": []byte(`"HUNTER2"`)}[name]
		return b, ok
	}
	for s, want := range map[string][]byte{"{hex}01{hex}": {0x0a, 0xf0, 1, 0x0a, 0xf0}, "": {}, "{number}": nil, "{list}": nil,
		"{truth}": nil, "{half}{half}": nil, "{text}": nil, "{gone}": nil} {
		if got, ok := roost.FillBytes(s, lookup); ok != (want != nil) || !bytes.Equal(got, want) {
			t.Errorf("FillBytes(%s) = % x, %v; want % x", s, got, ok, want)
		}
	}
}

// FuzzIPMIStep reads a step over IPMI of whatever members: one that reads is one that a run can send, and one that does
// not is refused in fixed words.
func FuzzIPMIStep(f *testing.F) {
	words := map[string]bool{}
	for _, c := range slices.Concat(scRefusals, scScheduleRefusals) {
		words[unplaced(c.why)] = true
	}
	for _, c := range slices.Concat(scIPMIRefusals, scIPMIAccepted) {
		if _, step, ok := strings.Cut(c.body, "  - ipmi: "); ok {
			f.Add(strings.TrimSuffix(step, "\n"))
		}
	}
	f.Fuzz(func(t *testing.T, step string) {
		s, err := roost.ReadScenario([]byte(scIPMI() + "  - ipmi: " + step + "\n"))
		if err != nil {
			if why := unplaced(err.Error()); !words[why] && !slices.Contains(machineSaid, why) {
				t.Fatalf("a refusal outside the vocabulary: %q", err)
			}
			return
		}
		for _, st := range s.Steps {
			i := st.IPMI
			if i == nil || i.Refused() {
				continue
			}
			if suite, ok := i.Cipher(); !ok || suite.ID != 17 && roost.Num(suite.ID) != *i.Suite {
				t.Fatalf("the suite %v, %v", suite, ok)
			}
			if p := i.Privilege(); p < ipmi.PrivilegeCallback || p > ipmi.PrivilegeAdministrator {
				t.Fatalf("the level %d", p)
			}
			netFn, command := uint8(*i.NetFn), uint8(*i.Command) //nolint:gosec // judged by the read
			if text, ok := i.Data.V.(string); ok && !strings.Contains(text, "{") {
				if data, ok := roost.FillBytes(text, nil); !ok || len(data) > roost.MaxIPMIData {
					t.Fatalf("data of %d bytes, %v", len(data), ok)
				}
			}
			// A network function has six bits.
			if netFn > 0x3f || roost.Num(netFn) != *i.NetFn || roost.Num(command) != *i.Command {
				t.Fatalf("a command that cannot be sent: %d, %d", *i.NetFn, *i.Command)
			}
		}
	})
}
