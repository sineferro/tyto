// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"crypto/tls"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func hdr(name, value string) wire.Header { return wire.Header{Name: name, Value: value} }

// answer is a rule answering path with status, a Content-Length for body, and any extra headers before it.
func answer(path string, status int, reason, body string, extra ...wire.Header) stubbmc.Rule {
	return stubbmc.Rule{Match: stubbmc.Match{Path: path}, Respond: reply(status, reason, body, extra...)}
}

func reply(status int, reason, body string, extra ...wire.Header) stubbmc.Respond {
	r := stubbmc.Respond{Status: status, Reason: reason, Headers: extra}
	r.Headers = append(r.Headers, hdr("Content-Length", strconv.Itoa(len(body))))
	if body != "" {
		r.Body = []byte(body)
	}
	return r
}

func ok(path, body string) stubbmc.Rule { return answer(path, 200, "OK", body) }

func fault(path string, f stubbmc.Fault, r stubbmc.Respond) stubbmc.Rule {
	return stubbmc.Rule{Match: stubbmc.Match{Path: path}, Fault: f, Respond: r}
}

// framed is a 200 with an 8-byte body and its length.
func framed() stubbmc.Respond { return reply(200, "", "abcdefgh") }

func admin() *stubbmc.Auth { return &stubbmc.Auth{User: "admin", Password: "fake-pass"} }

func sessionsOK() *stubbmc.Sessions {
	return &stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: stubbmc.DeleteOK}
}

// withRules is script with its rules, which come first.
func withRules(sc *stubbmc.Script, rules ...stubbmc.Rule) *stubbmc.Script {
	sc.Rules = rules
	return sc
}

func concurrentScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Auth: admin()},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Hit", Ordinal: 10}, Respond: reply(200, "OK", "tenth")},
		ok("/redfish/v1/Hit", "hit"))
}

func faultsConnectionsScript() *stubbmc.Script {
	return &stubbmc.Script{Connections: []stubbmc.ConnRule{{Ordinal: 1, Fault: stubbmc.ConnReset},
		{Ordinal: 2, Fault: stubbmc.ConnTLSFail}, {Ordinal: 3, Fault: stubbmc.ConnSilent}}}
}

// The bodies are 9 bytes so the mid-body cut shows its rounding.
func faultsRulesScript() *stubbmc.Script {
	nine := reply(200, "OK", "abcdefghi")
	eight := reply(200, "OK", "abcdefgh")
	late := nine
	late.Delay = 2 * time.Second
	return withRules(&stubbmc.Script{},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Reset"}, Fault: stubbmc.FaultReset},
		fault("/redfish/v1/MidBody", stubbmc.FaultResetMidBody, nine),
		fault("/redfish/v1/LateMidBody", stubbmc.FaultResetMidBody, late),
		fault("/redfish/v1/Truncated", stubbmc.FaultCloseAfterHeaders, eight),
		fault("/redfish/v1/CutHead", stubbmc.FaultCloseInHead, eight),
		fault("/redfish/v1/StalledHead", stubbmc.FaultHangInHead, eight))
}

func hangScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Tree: tree, Auth: admin()},
		stubbmc.Rule{Match: stubbmc.Match{Method: "DELETE", Path: "/redfish/v1/SessionService/Sessions/*"},
			Fault: stubbmc.FaultHang})
}

func noAuthScript() *stubbmc.Script { return &stubbmc.Script{Tree: tree} }

func noTreeScript() *stubbmc.Script { return &stubbmc.Script{Auth: admin()} }

// The three Monitor rules make a task-monitor sequence by ordinal.
func protocolScript() *stubbmc.Script {
	const monitor = "/redfish/v1/TaskService/Tasks/1/Monitor"
	accepted := reply(202, "Accepted", "", hdr("Location", monitor))
	return withRules(&stubbmc.Script{Tree: tree},
		answer("/redfish/v1/Busy", 503, "Service Unavailable", "", hdr("Retry-After", "120")),
		answer("/redfish/v1/BusyUntil", 503, "Service Unavailable", "", hdr("Retry-After", "Wed, 21 Oct 2026 07:28:00 GMT")),
		answer("/redfish/v1/Throttled", 429, "Too Many Requests", "", hdr("Retry-After", "5")),
		answer("/redfish/v1/Html", 500, "Internal Server Error", "<html>err</html>", hdr("Content-Type", "text/html")),
		answer("/redfish/v1/Plain", 400, "Bad Request", "bad", hdr("Content-Type", "text/plain")),
		answer("/redfish/v1/Empty", 500, "Internal Server Error", ""),
		stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Systems",
			Headers: []wire.Header{hdr("If-None-Match", `"1"`), hdr("X-Probe", "a")}},
			Respond: stubbmc.Respond{Status: 304, Reason: "Not Modified", Headers: []wire.Header{hdr("ETag", `"1"`)}}},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Probe", Headers: []wire.Header{hdr("X-Probe", "a")}, Ordinal: 2},
			Respond: reply(200, "OK", "second")},
		ok("/redfish/v1/Probe", "probe"),
		stubbmc.Rule{Match: stubbmc.Match{Path: monitor, Ordinal: 1}, Respond: accepted},
		stubbmc.Rule{Match: stubbmc.Match{Path: monitor, Ordinal: 2}, Respond: accepted},
		ok(monitor, "done"),
		answer("/redfish/v1/Old", 301, "Moved Permanently", "", hdr("Location", "/redfish/v1/Systems")),
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/EventService/SSE"}, Respond: stubbmc.Respond{Status: 200,
			Reason: "OK", Headers: []wire.Header{hdr("Content-Type", "text/event-stream")}, Body: []byte("data: x\n\n"),
			Repeat: time.Second}})
}

func refuseScript() *stubbmc.Script {
	return &stubbmc.Script{Tree: tree, Refuse: []stubbmc.Window{{For: 5 * time.Second},
		{From: 10 * time.Second, For: 30 * time.Second}}}
}

func scriptedFramingScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Tree: tree},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/NoLength"},
			Respond: stubbmc.Respond{Status: 200, Reason: "OK", Body: []byte("abc")}},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Closing"}, Respond: stubbmc.Respond{Status: 200, Reason: "OK",
			Headers: []wire.Header{hdr("Content-Length", "2"), hdr("Connection", "close")}, Body: []byte("ok")}},
		ok("/redfish/v1/Framed", "ok"),
		stubbmc.Rule{Match: stubbmc.Match{Method: "HEAD", Path: "/redfish/v1/Head"}, Respond: reply(200, "OK", "body")},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/ClosingFirst"},
			Respond: stubbmc.Respond{Status: 200, Reason: "OK", Body: []byte("ok"),
				Headers: []wire.Header{hdr("Connection", "close"), hdr("Content-Length", "2")}}})
}

func sessionsScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Tree: tree, Auth: admin(), Sessions: &stubbmc.Sessions{Idle: 30 * time.Minute,
		Cap: new(2), Location: stubbmc.LocationPath, Delete: stubbmc.DeleteOK,
		Refusal: &stubbmc.Respond{Status: 503, Reason: "Service Unavailable", Body: []byte("full"),
			Headers: []wire.Header{hdr("Content-Length", "4")}}}},
		stubbmc.Rule{Match: stubbmc.Match{Method: "POST", Path: "/redfish/v1/SessionService/Sessions",
			Headers: []wire.Header{hdr("X-Script", "refuse")}}, Respond: reply(401, "Unauthorized", "scripted")})
}

// One rule for each way a response can end a connection.
func sidesScript() *stubbmc.Script {
	delayed, trickled, late := framed(), framed(), framed()
	repeated := stubbmc.Respond{Status: 200, Body: []byte("data: x\n\n"), Repeat: time.Second}
	delayed.Delay = 30 * time.Second
	trickled.Trickle = &stubbmc.Trickle{Bytes: 2, Every: time.Second}
	late.Delay = 30 * time.Second
	return withRules(&stubbmc.Script{},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/hang"}, Fault: stubbmc.FaultHang},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/reset"}, Fault: stubbmc.FaultReset},
		fault("/mid", stubbmc.FaultResetMidBody, framed()),
		fault("/cut", stubbmc.FaultCloseAfterHeaders, framed()),
		stubbmc.Rule{Match: stubbmc.Match{Path: "/unframed"},
			Respond: stubbmc.Respond{Status: 200, Body: []byte("abcdefgh")}},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/framed"}, Respond: framed()},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/delay"}, Respond: delayed},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/trickle"}, Respond: trickled},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/repeat"}, Respond: repeated},
		fault("/late-mid", stubbmc.FaultResetMidBody, late))
}

// The trickled body is 10 bytes so its last piece is short.
func timingScript() *stubbmc.Script {
	slow := reply(200, "OK", "abcdef")
	slow.Delay, slow.Trickle = 2*time.Second, &stubbmc.Trickle{Bytes: 3, Every: time.Second}
	trickled := reply(200, "OK", "abcdefghij")
	trickled.Trickle = &stubbmc.Trickle{Bytes: 4, Every: time.Second}
	delayed := reply(200, "OK", "ok")
	delayed.Delay = 30 * time.Second
	return withRules(&stubbmc.Script{},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Delayed"}, Respond: delayed},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Trickled"}, Respond: trickled},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/SlowStart"}, Respond: slow},
		stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Stalled"}, Fault: stubbmc.FaultHang})
}

// A tree held back 2 s from 10 s until 60 s; the rule and the session service are never held.
func treeDelayScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Tree: tree, Auth: admin(), Sessions: sessionsOK(),
		TreeDelay: []stubbmc.DelayFrom{{}, {From: 10 * time.Second, Delay: 2 * time.Second}, {From: 60 * time.Second}}},
		ok("/redfish/v1/Ruled", "ok"))
}

func headersScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Auth: admin()},
		stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Chassis/1"},
			Respond: stubbmc.Respond{Status: 200, Reason: "OK", Body: []byte("{}"),
				Headers: []wire.Header{hdr("ETag", `W/"1"`), hdr("etag", `"2"`), hdr("Allow", "GET"), hdr("Allow", "HEAD"),
					hdr("Content-Length", "2")}}})
}

// 2^60+1 does not survive float64, so a decode and re-encode would show.
func bignumScript() *stubbmc.Script {
	body := "{ \"Big\" :1152921504606846977 ,\n\t\"Odd\":  [ ]   }\n"
	return withRules(&stubbmc.Script{Auth: admin()},
		stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/Odd"},
			Respond: reply(200, "OK", body, hdr("Content-Type", "application/json"))})
}

func mockupScript() *stubbmc.Script { return &stubbmc.Script{Tree: tree, Auth: admin()} }

// Chassis/1U exists in the tree, so a request no rule takes visibly falls through to it. The ordinal rule follows
// the rule that answers $expand=., so its count must include requests an earlier rule answered.
func rulesScript() *stubbmc.Script {
	get := func(path string) stubbmc.Match { return stubbmc.Match{Method: "GET", Path: path} }
	expand, second, only := get("/redfish/v1/Chassis/1U"), get("/redfish/v1/Chassis/1U"), get("/redfish/v1/Chassis/1U")
	expand.Query, second.Ordinal, only.Query = "$expand=.", 2, "only"
	systems := get("/redfish/v1/Systems")
	systems.Ordinal = 2
	return withRules(&stubbmc.Script{Tree: tree, Auth: admin()},
		stubbmc.Rule{Match: expand, Respond: reply(200, "OK", "expand")},
		stubbmc.Rule{Match: second, Respond: reply(503, "Service Unavailable", "second")},
		stubbmc.Rule{Match: only, Respond: reply(200, "OK", "only")},
		stubbmc.Rule{Match: stubbmc.Match{Method: "DELETE", Path: "/redfish/v1/SessionService/Sessions/*"},
			Respond: stubbmc.Respond{Status: 204, Reason: "No Content"}},
		ok("/redfish/v1/Any", "any"),
		stubbmc.Rule{Match: get("/redfish/v1/Open"), NoAuth: true, Respond: reply(200, "OK", "open")},
		stubbmc.Rule{Match: systems, Respond: reply(200, "OK", "systems-second")})
}

// The rule takes /redfish/v1/ only from a request carrying its header, without NoAuth.
func headerRuleScript() *stubbmc.Script {
	return withRules(&stubbmc.Script{Tree: tree, Auth: admin()}, stubbmc.Rule{Match: stubbmc.Match{Method: "GET",
		Path: "/redfish/v1/", Headers: []wire.Header{hdr("X-Case", "rule")}}, Respond: reply(200, "OK", "rule")})
}

func TestScriptValidation(t *testing.T) {
	rule := func(r stubbmc.Rule) *stubbmc.Script {
		if r.Match.Path == "" {
			r.Match.Path = "/x"
		}
		return &stubbmc.Script{Rules: []stubbmc.Rule{r}}
	}
	respond := func(r stubbmc.Respond) *stubbmc.Script { return rule(stubbmc.Rule{Respond: r}) }
	faulted := func(f stubbmc.Fault, r stubbmc.Respond) *stubbmc.Script {
		return rule(stubbmc.Rule{Fault: f, Respond: r})
	}
	raw := func(r stubbmc.Rule, end stubbmc.RawEnd, bytes string) *stubbmc.Script {
		r.Raw = &stubbmc.Raw{End: end, Bytes: []byte(bytes)}
		return rule(r)
	}
	sessions := func(s stubbmc.Sessions) *stubbmc.Script { return &stubbmc.Script{Auth: admin(), Sessions: &s} }
	tidy := func(s stubbmc.Sessions) stubbmc.Sessions {
		s.Location, s.Delete = stubbmc.LocationPath, stubbmc.DeleteOK
		return s
	}
	swap := func(w stubbmc.Swap) *stubbmc.Script { return &stubbmc.Script{TLS: &stubbmc.TLS{Swap: &w}} }
	conn := func(ordinal int, f stubbmc.ConnFault) *stubbmc.Script {
		return &stubbmc.Script{Connections: []stubbmc.ConnRule{{Ordinal: ordinal, Fault: f}}}
	}
	refusal := &stubbmc.Respond{Status: 503}
	ok200, headers := stubbmc.Respond{Status: 200}, func(name, value string) stubbmc.Respond {
		return stubbmc.Respond{Status: 200, Headers: []wire.Header{hdr(name, value)}}
	}
	for name, sc := range map[string]*stubbmc.Script{
		"status 100": respond(stubbmc.Respond{Status: 100}),
		"status 999": respond(stubbmc.Respond{Status: 999}),
		"tabs in a reason, a header and a match header": rule(stubbmc.Rule{
			Match:   stubbmc.Match{Headers: []wire.Header{hdr("X", "a\tb")}},
			Respond: stubbmc.Respond{Status: 200, Reason: "O\tK", Headers: []wire.Header{hdr("X", "a\tb\u00e9")}}}),
		"a hang without a respond":  rule(stubbmc.Rule{Fault: stubbmc.FaultHang}),
		"a cap of 1 with a refusal": sessions(tidy(stubbmc.Sessions{Cap: new(1), Refusal: refusal})),
	} {
		s := stubbmc.New(sc, clock.NewDriven(epoch))
		if err := s.Start(); err != nil {
			t.Errorf("%s: Start = %v, want it served", name, err)
		} else {
			s.Close()
		}
	}
	for _, c := range []struct {
		name   string
		sc     *stubbmc.Script
		reason string
	}{
		{"an unknown fault", faulted("explode", ok200), `unknown fault "explode"`},
		{"neither respond nor fault", rule(stubbmc.Rule{}), "neither respond nor fault"},
		{"a hang with a respond", faulted(stubbmc.FaultHang, ok200), "hang takes no respond"},
		{"a reset with a respond", faulted(stubbmc.FaultReset, ok200), "reset takes no respond"},
		{"a truncation without a respond", faulted(stubbmc.FaultCloseAfterHeaders, stubbmc.Respond{}),
			"close-after-headers needs a respond"},
		{"a mid-body reset without a respond", faulted(stubbmc.FaultResetMidBody, stubbmc.Respond{}),
			"reset-mid-body needs a respond"},
		{"status 99", respond(stubbmc.Respond{Status: 99}), "status 99"},
		{"status 1000", respond(stubbmc.Respond{Status: 1000}), "status 1000"},
		{"a negative ordinal", rule(stubbmc.Rule{Match: stubbmc.Match{Ordinal: -1}, Respond: ok200}), "negative ordinal"},
		{"a bad path pattern", rule(stubbmc.Rule{Match: stubbmc.Match{Path: "/[x"}, Respond: ok200}),
			"syntax error in pattern"},
		{"a negative delay", respond(stubbmc.Respond{Status: 200, Delay: -time.Second}), `duration "-1s"`},
		{"a trickle of no bytes", respond(stubbmc.Respond{Status: 200, Trickle: &stubbmc.Trickle{Every: time.Second}}),
			"trickle needs bytes and every"},
		{"a reason with CRLF", respond(stubbmc.Respond{Status: 200, Reason: "OK\r\nX-Injected: 1"}),
			`reason "OK\r\nX-Injected: 1" holds a control byte`},
		{"a header name with LF", respond(headers("X\nY", "")), `header name "X\nY" holds a control byte`},
		{"a header value with NUL", respond(headers("X", "a\x00b")), `header value "a\x00b" holds a control byte`},
		{"a match header with LF", rule(stubbmc.Rule{Match: stubbmc.Match{Headers: []wire.Header{hdr("X\nY", "")}},
			Respond: ok200}), "match: header name"},
		{"a connection fault that is a rule fault", conn(1, "hang"), `unknown fault "hang"`},
		{"a connection ordinal of 0", conn(0, stubbmc.ConnReset), "ordinal 0 is not positive"},
		{"sessions without auth", &stubbmc.Script{Sessions: sessionsOK()}, "sessions need auth"},
		{"a cap of 0", sessions(tidy(stubbmc.Sessions{Cap: new(0), Refusal: refusal})), "cap 0 is below 1"},
		{"a cap without a refusal", sessions(tidy(stubbmc.Sessions{Cap: new(2)})), "cap without refusal"},
		{"a refusal with timing", sessions(tidy(stubbmc.Sessions{Refusal: &stubbmc.Respond{Status: 503, Delay: time.Second}})),
			"refusal takes no timing"},
		{"a relative location", sessions(stubbmc.Sessions{Location: "relative", Delete: stubbmc.DeleteOK}),
			`location "relative"`},
		{"an unknown delete", sessions(stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: "maybe"}), `delete "maybe"`},
		{"a swap with both", swap(stubbmc.Swap{Ordinal: 2, At: time.Second}), "swap needs exactly one of ordinal and at"},
		{"a swap with neither", swap(stubbmc.Swap{}), "swap needs exactly one of ordinal and at"},
		{"a swap at a negative ordinal", swap(stubbmc.Swap{Ordinal: -1}), "ordinal -1 is negative"},
		{"a certificate without its DER", &stubbmc.Script{TLS: &stubbmc.TLS{Cert: &tls.Certificate{PrivateKey: struct{}{}}}},
			"certificate needs its DER and its key"},
		{"a swap certificate without its key", &stubbmc.Script{TLS: &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 2,
			Cert: &tls.Certificate{Certificate: [][]byte{{1}}}}}}, "certificate needs its DER and its key"},
		{"a raw answer with a respond", raw(stubbmc.Rule{Respond: ok200}, stubbmc.RawClose, ""),
			"raw takes neither respond nor fault"},
		{"a raw answer with a fault", raw(stubbmc.Rule{Fault: stubbmc.FaultReset}, stubbmc.RawClose, ""),
			"raw takes neither respond nor fault"},
		{"a raw answer with no end", raw(stubbmc.Rule{}, "", "x"), `unknown raw end ""`},
		{"an endless raw answer of no bytes", raw(stubbmc.Rule{}, stubbmc.RawEndless, ""), "endless raw needs bytes"},
	} {
		s := stubbmc.New(c.sc, clock.NewDriven(epoch))
		err := s.Start()
		if err == nil {
			s.Close()
			t.Errorf("%s: Start = nil, want a refusal", c.name)
		} else if !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: Start = %v, want it to say %q", c.name, err, c.reason)
		}
	}
}
