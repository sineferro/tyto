// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// bmcMark is planted in what the BMC sends, so an error or a log line that quotes it is seen to.
const bmcMark = "QZX-BMC-MARK"

// The run's thresholds. The back-off base is above the interval, so the logout after an unhealthy stop,
// which follows the back-off alone, still comes an interval after the request before it.
const (
	byteInterval    = time.Second
	byteTimeout     = 5 * time.Second
	byteMaxBody     = 64 << 10
	byteMaxRequests = 40
	// A run that has not ended by then is stuck, whatever its clock does.
	byteWatchdog = time.Hour
)

// How a request is answered, chosen per request in the order the stub reads them.
const (
	byStub = iota // the stub's own well-formed answer
	byBytes
	byReset
	byStall
	answerWays
)

// How a dial is met, chosen per dial in order.
const (
	dialServed = iota
	dialRefused
	dialAlert
	dialClosed
	dialNotTLS
	dialSilent
	dialReset
	dialWays
)

var dialFaults = map[int]stubbmc.ConnFault{dialAlert: stubbmc.ConnTLSAlert, dialClosed: stubbmc.ConnCloseInHandshake,
	dialNotTLS: stubbmc.ConnTLSFail, dialSilent: stubbmc.ConnSilent, dialReset: stubbmc.ConnReset}

// statusMenu's first wholeStatuses lines are whole 2xx status lines.
var statusMenu = []string{"HTTP/1.1 200 OK", "HTTP/1.1 201 Created", "HTTP/1.1 204 No Content", "HTTP/1.0 200 OK",
	"HTTP/1.1 401 Unauthorized", "HTTP/1.1 503 Service Unavailable", "HTTP/1.1 429 Too Many Requests",
	"HTTP/1.1 500 " + bmcMark, "HTTP/1.1 404 Not Found", "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK",
	"HTTP/1.1 200 \xff" + bmcMark, "HTTP/1.1 2000 OK", "HTTP/1.1 20 OK", "HTTP/2 200", "http/1.1 200 OK", "HTTP/1.1 200",
	"", " HTTP/1.1 200 OK"}

const wholeStatuses = 4

// headerLine is one line of a head; whole when no reader of a head stops at it.
type headerLine struct {
	text  string
	whole bool
}

var lineMenu = []headerLine{
	{"Content-Type: application/json", true}, {"X-Auth-Token: tok-" + bmcMark, true}, {"Location: " + session1, true},
	{"Location: " + coll + "/2", true}, {"X-Auth-Token: ", true},
	{"Location: https://elsewhere.example" + coll + "/3", true}, {"Location: " + coll + "/4?q", true},
	{"Retry-After: 1", true}, {"Retry-After: " + bmcMark, true}, {"Retry-After: 99999999999999999999", true},
	{"Retry-After: Mon, 23 Nov 2026 09:00:30 GMT", true}, {"Date: Mon, 23 Nov 2026 09:00:00 GMT", true},
	{"Date: " + bmcMark, true}, {"Connection: close", true}, {"Set-Cookie: sid=" + bmcMark, true},
	{"Content-Type: text/event-stream", true},
	{"X-Auth-Token : " + bmcMark, false}, {"No colon " + bmcMark, false}, {" folded " + bmcMark, false},
	{"Content-Length: 5", false}, {"Content-Length: 99999999999999999999", false}, {"Content-Length: -1", false},
	{"Transfer-Encoding: chunked", false}, {"Transfer-Encoding: gzip, chunked", false}, {bmcMark + "\x00: x", false},
}

// How a raw answer's body is framed.
const (
	frameLength = iota
	frameNone
	frameChunked
	frameBadChunks
	frameShort
	frameHuge
	frameTrailer
	frameWays
)

var rawEnds = []stubbmc.RawEnd{stubbmc.RawKeep, stubbmc.RawClose, stubbmc.RawReset, stubbmc.RawHang, stubbmc.RawEndless}

// byteSource hands out the fuzz input: choices from plan, zero once it runs out, and pieces of raw bytes, split
// at each NUL, none once they run out.
type byteSource struct {
	plan   []byte
	pieces [][]byte
}

func (s *byteSource) next() int {
	if len(s.plan) == 0 {
		return 0
	}
	b := s.plan[0]
	s.plan = s.plan[1:]
	return int(b)
}

func (s *byteSource) piece() []byte {
	if len(s.pieces) == 0 {
		return nil
	}
	p := s.pieces[0]
	s.pieces = s.pieces[1:]
	return p
}

// scriptedAnswer is how one request is answered, and the session a login answered so hands over for
// certain: "" when it hands over none, or the head is not certain to give it whole.
type scriptedAnswer struct {
	way     int
	raw     *stubbmc.Raw
	session string
}

type byteRun struct {
	dials   []int
	answers map[int]scriptedAnswer // by the request's place in the stub's log, from 1
}

func decodeBytes(plan, raw []byte) byteRun {
	src := &byteSource{plan: plan}
	if len(raw) > 0 {
		src.pieces = bytes.Split(raw, []byte{0})
	}
	run := byteRun{answers: map[int]scriptedAnswer{}}
	for range src.next() % 8 {
		run.dials = append(run.dials, src.next()%dialWays)
	}
	for k := 1; k <= 2*byteMaxRequests && len(src.plan) > 0; k++ {
		a := scriptedAnswer{way: src.next() % answerWays}
		if a.way == byBytes {
			a.raw, a.session = rawAnswer(src)
		}
		run.answers[k] = a
	}
	return run
}

// rawAnswer builds a head, its framing, a body and an end from src.
func rawAnswer(src *byteSource) (*stubbmc.Raw, string) {
	var b bytes.Buffer
	pick := src.next() % (len(statusMenu) + 1)
	if pick < len(statusMenu) {
		b.WriteString(statusMenu[pick])
	} else {
		b.Write(src.piece())
	}
	b.WriteString("\r\n")
	sound := pick < wholeStatuses
	var token, location string
	tokenAt, locationAt := 0, 0
	for range src.next() % 6 {
		pick := src.next() % (len(lineMenu) + 1)
		if pick == len(lineMenu) {
			b.Write(src.piece())
			b.WriteString("\r\n")
			sound = false
			continue
		}
		l := lineMenu[pick]
		b.WriteString(l.text + "\r\n")
		sound = sound && l.whole
		if !sound {
			continue
		}
		name, value, _ := strings.Cut(l.text, ": ")
		switch {
		case name == "X-Auth-Token" && tokenAt == 0:
			token, tokenAt = value, b.Len()
		case name == "Location" && locationAt == 0:
			location, locationAt = value, b.Len()
		}
	}
	var body []byte
	switch src.next() % 4 {
	case 0:
		body = []byte("{}")
	case 1:
		body = []byte(`{"Name":"` + bmcMark + `"}`)
	case 2:
		body = src.piece()
	}
	framed(&b, src, body)
	out := b.Bytes()
	end := rawEnds[src.next()%len(rawEnds)]
	if src.next()%4 == 1 {
		out = out[:(src.next()<<8|src.next())%(len(out)+1)]
	}
	if end == stubbmc.RawEndless && len(out) == 0 {
		end = stubbmc.RawClose
	}
	session := ""
	if token != "" && strings.HasPrefix(location, coll+"/") && !strings.ContainsAny(location, "?#") &&
		len(out) >= max(tokenAt, locationAt) {
		session = location
	}
	return &stubbmc.Raw{Bytes: out, End: end}, session
}

// framed ends the head in b and adds body, framed one way or another.
func framed(b *bytes.Buffer, src *byteSource, body []byte) {
	chunks := func() {
		if len(body) > 0 {
			fmt.Fprintf(b, "%x\r\n%s\r\n", len(body), body)
		}
	}
	switch src.next() % frameWays {
	case frameLength:
		fmt.Fprintf(b, "Content-Length: %d\r\n\r\n%s", len(body), body)
	case frameNone:
		fmt.Fprintf(b, "\r\n%s", body)
	case frameChunked:
		b.WriteString("Transfer-Encoding: chunked\r\n\r\n")
		chunks()
		b.WriteString("0\r\n\r\n")
	case frameBadChunks:
		b.WriteString("Transfer-Encoding: chunked\r\n\r\n")
		switch src.next() % 6 {
		case 0:
			fmt.Fprintf(b, "zz\r\n%s\r\n0\r\n\r\n", body)
		case 1:
			fmt.Fprintf(b, "%x\r\n%s", len(body)+10, body)
		case 2:
			chunks()
		case 3:
			fmt.Fprintf(b, "ffffffffffffffffffff\r\n%s", body)
		case 4:
			fmt.Fprintf(b, "-1\r\n%s\r\n0\r\n\r\n", body)
		case 5:
			fmt.Fprintf(b, "%x;%s\r\n%s0\r\n\r\n", len(body), bmcMark, body)
		}
	case frameShort:
		fmt.Fprintf(b, "Content-Length: %d\r\n\r\n%s", len(body)+1+src.next(), body)
	case frameHuge:
		fmt.Fprintf(b, "Content-Length: 4611686018427387904\r\n\r\n%s", body)
	case frameTrailer:
		b.WriteString("Transfer-Encoding: chunked\r\n\r\n")
		chunks()
		b.WriteString("0\r\n")
		if pick := src.next() % (len(lineMenu) + 1); pick < len(lineMenu) {
			b.WriteString(lineMenu[pick].text + "\r\n")
		} else {
			b.Write(src.piece())
			b.WriteString("\r\n")
		}
		b.WriteString("\r\n")
	}
}

func (run byteRun) rules() []stubbmc.Rule {
	var rules []stubbmc.Rule
	for k, a := range run.answers {
		m := stubbmc.Match{Ordinal: k}
		switch a.way {
		case byBytes:
			rules = append(rules, stubbmc.Rule{Match: m, Raw: a.raw})
		case byReset:
			rules = append(rules, stubbmc.Rule{Match: m, Fault: stubbmc.FaultReset})
		case byStall:
			rules = append(rules, stubbmc.Rule{Match: m, Fault: stubbmc.FaultHang})
		}
	}
	return rules
}

// connections are the faults run.dials give the connections the stub accepts: a refused dial is never
// accepted, so does not count.
func (run byteRun) connections() []stubbmc.ConnRule {
	var out []stubbmc.ConnRule
	accepted := 0
	for _, d := range run.dials {
		if d == dialRefused {
			continue
		}
		accepted++
		if f, ok := dialFaults[d]; ok {
			out = append(out, stubbmc.ConnRule{Ordinal: accepted, Fault: f})
		}
	}
	return out
}

// refusing reaches the stub as b.dial does, but refuses the dials run.dials says to.
type refusing struct {
	mu    sync.Mutex
	b     *bmc
	dials []int
	n     int
}

func (r *refusing) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	r.mu.Lock()
	r.n++
	refused := r.n <= len(r.dials) && r.dials[r.n-1] == dialRefused
	r.mu.Unlock()
	if refused {
		return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	return r.b.dial(ctx, network, addr)
}

func byteArgs(t *testing.T, target, out string) []string {
	t.Helper()
	return fileArgs(t, []string{"--target", target, "--label", "plat", "--out", out, "--interval", byteInterval.String(),
		"--timeout", byteTimeout.String(), "--backoff-base", "2s", "--backoff-cap", "8s", "--retries", "1",
		"--error-run", "3", "--max-requests", strconv.Itoa(byteMaxRequests), "--max-runtime", "10m",
		"--latency-factor", "1", "--health-fails", "2", "--max-unhealthy", "1m", "--max-body", strconv.Itoa(byteMaxBody),
		"--no-probes", "--pass2", "none", "--insecure"}, false)
}

// planOf is a plan's bytes: how each dial is met, then each request's answer in turn.
func planOf(dials []int, answers ...[]byte) []byte {
	out := []byte{byte(len(dials))}
	for _, d := range dials {
		out = append(out, byte(d))
	}
	return slices.Concat(append([][]byte{out}, answers...)...)
}

// rawOf is a plan's bytes for a raw answer: its status, its lines, its body, its framing and the byte that framing
// takes, if any, and its end, the bytes not cut.
func rawOf(status int, lines []int, body, frame, extra int, end stubbmc.RawEnd) []byte {
	out := []byte{byBytes, byte(status), byte(len(lines))}
	for _, l := range lines {
		out = append(out, byte(l))
	}
	out = append(out, byte(body), byte(frame))
	if frame == frameBadChunks || frame == frameShort || frame == frameTrailer {
		out = append(out, byte(extra))
	}
	return append(out, byte(slices.Index(rawEnds, end)), 0)
}

// The places of lineMenu's lines the seeds use, and of the pieces' line.
const (
	lineJSON, lineToken, lineSession1, lineSession2, lineNoToken = 0, 1, 2, 3, 4
	lineRetryMark, lineDateMark, lineClose, lineStream           = 8, 12, 13, 15
	lineBadColon, lineNoColon, lineFolded, lineLength5           = 16, 17, 18, 19
	lineHugeLength, lineChunked, lineNUL                         = 20, 22, 24
)

// The places of statusMenu's lines the seeds use.
const statusOK, statusCreated, status401, status503, status500Mark = 0, 1, 4, 5, 7

var (
	stubbed   = []byte{byStub}
	loginLine = []int{lineToken, lineSession1}
	// rootClosing answers the root whole, then closes, so the login goes on a second connection.
	rootClosing = whole(statusOK, []int{lineJSON}, stubbmc.RawClose)
)

// whole is a raw answer of an empty JSON object, framed by its length.
func whole(status int, lines []int, end stubbmc.RawEnd) []byte {
	return rawOf(status, lines, 0, frameLength, 0, end)
}

// stubThen is a plan whose first n requests the stub answers, then a.
func stubThen(n int, a ...[]byte) []byte {
	return planOf(nil, slices.Concat(slices.Repeat(stubbed, n), slices.Concat(a...)))
}

// byteSeeds are the cases the corpus starts from, by name: a plan and the raw pieces it draws on.
var byteSeeds = map[string][2][]byte{
	"well formed":              {},
	"a raw login":              {stubThen(1, whole(statusCreated, slices.Concat(loginLine, []int{lineJSON}), stubbmc.RawKeep))},
	"a raw login closing":      {stubThen(1, whole(statusCreated, []int{lineToken, lineSession2}, stubbmc.RawClose))},
	"a login with no token":    {stubThen(1, whole(statusCreated, []int{lineNoToken, lineSession1}, stubbmc.RawKeep))},
	"a login cut mid-body":     {stubThen(1, rawOf(statusCreated, loginLine, 1, frameShort, 9, stubbmc.RawReset))},
	"a login stalled mid-body": {stubThen(1, rawOf(statusCreated, loginLine, 1, frameShort, 9, stubbmc.RawHang))},
	"a login, a bad line first": {stubThen(1, whole(statusCreated, []int{lineBadColon, lineToken, lineSession1},
		stubbmc.RawKeep))},
	"a login, a bad line after": {stubThen(1, whole(statusCreated, []int{lineToken, lineSession1, lineNoColon},
		stubbmc.RawKeep))},
	"a session in a trailer": {stubThen(1, rawOf(statusCreated, []int{lineToken}, 0, frameTrailer, lineSession1,
		stubbmc.RawKeep))},
	"duplicate sessions": {stubThen(1, whole(statusCreated, []int{lineToken, lineToken, lineSession2, lineSession1},
		stubbmc.RawKeep))},
	"a huge length":             {stubThen(7, rawOf(statusOK, nil, 1, frameHuge, 0, stubbmc.RawClose))},
	"a body cut by a reset":     {stubThen(4, rawOf(statusOK, nil, 1, frameShort, 40, stubbmc.RawReset))},
	"a body cut by a close":     {stubThen(4, rawOf(statusOK, nil, 1, frameShort, 40, stubbmc.RawClose))},
	"a body stalled":            {stubThen(4, rawOf(statusOK, nil, 1, frameShort, 40, stubbmc.RawHang))},
	"a body without end":        {stubThen(8, rawOf(statusOK, []int{lineJSON}, 1, frameNone, 0, stubbmc.RawEndless))},
	"a head without end":        {stubThen(3, rawOf(statusOK, []int{lineDateMark}, 0, frameNone, 0, stubbmc.RawEndless))},
	"an event stream":           {stubThen(5, rawOf(statusOK, []int{lineStream}, 1, frameNone, 0, stubbmc.RawEndless))},
	"a reset before the status": {stubThen(3, []byte{byReset})},
	"a stall past the timeout":  {stubThen(3, []byte{byStall})},
	"a stalled login":           {stubThen(1, []byte{byStall})},
	"a stalled logout":          {stubThen(12, []byte{byStall})},
	"a 401, then a new login":   {stubThen(4, whole(status401, nil, stubbmc.RawKeep))},
	"a marked 503, 503 and 500": {stubThen(4, whole(status503, []int{lineRetryMark}, stubbmc.RawKeep),
		whole(status503, []int{lineRetryMark}, stubbmc.RawKeep), whole(status500Mark, nil, stubbmc.RawClose))},
	"a status from the pieces": {stubThen(3, rawOf(len(statusMenu), []int{len(lineMenu)}, 2, frameLength, 0, stubbmc.RawKeep)),
		[]byte("HTTP/1.1 200 " + bmcMark + "\x00X-" + bmcMark + ": \xfe\x00{\"Name\":\"\xff\"}")},
	"a root only a tolerant reader reads": {stubThen(0, rawOf(statusOK, nil, 2, frameLength, 0, stubbmc.RawKeep)),
		[]byte("{\"\xa7\":1}")},
	"a root that is no JSON": {stubThen(0, rawOf(statusOK, nil, 2, frameLength, 0, stubbmc.RawKeep)),
		[]byte("{\"\xa7")},
	"a refused first dial":    {planOf([]int{dialRefused})},
	"a refused second dial":   {planOf([]int{dialServed, dialRefused}, rootClosing)},
	"a TLS alert":             {planOf([]int{dialServed, dialAlert}, rootClosing)},
	"a close mid-handshake":   {planOf([]int{dialServed, dialClosed}, rootClosing)},
	"a reply that is not TLS": {planOf([]int{dialServed, dialNotTLS}, rootClosing)},
	"a silent accept":         {planOf([]int{dialServed, dialSilent}, rootClosing)},
	"a reset at accept":       {planOf([]int{dialServed, dialReset}, rootClosing)},
	"a logout meeting an alert": {planOf([]int{dialServed, dialAlert}, slices.Repeat(stubbed, 11),
		whole(statusOK, nil, stubbmc.RawClose))},
}

// seedStops are the stops some seeds end at.
var seedStops = map[string]capdir.Stop{
	// Its name is not UTF-8: a strict reader refuses the root, and the run ends there.
	"a root only a tolerant reader reads": capdir.StopPolicy,
	// No JSON at all names nothing, and the run goes on at the standard paths.
	"a root that is no JSON": capdir.StopComplete,
}

func FuzzBMCBytes(f *testing.F) {
	for _, s := range byteSeeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, plan, raw []byte) { inBubble(func(t *testing.T) { _ = bytesRun(t, plan, raw) })(t) })
}

// TestBMCBytes runs the seeds under the case's name, which the fuzz target's own runs of them cannot carry.
func TestBMCBytes(t *testing.T) {
	t.Run("T-CAP-255", func(t *testing.T) {
		for name, s := range byteSeeds {
			t.Run(name, inBubble(func(t *testing.T) {
				if got := bytesRun(t, s[0], s[1]); seedStops[name] != "" && got != seedStops[name] {
					t.Errorf("the run ended at %q, want %q", got, seedStops[name])
				}
			}))
		}
	})
}

// bytesRun runs the BMC plan and raw make, holds the run to what a run against any BMC must do, and returns where it
// stopped, none when it was refused before it ran.
func bytesRun(t *testing.T, plan, raw []byte) capdir.Stop {
	run := decodeBytes(plan, raw)
	withCredentials(t)
	b := serve(t, func(sc *stubbmc.Script) {
		scripted(session1, run.rules()...)(sc)
		sc.Connections = run.connections()
	})
	hooks.OnCaptureDial((&refusing{b: b, dials: run.dials}).dial)
	t.Cleanup(func() { hooks.OnCaptureDial(nil) })
	out := filepath.Join(t.TempDir(), "out")
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watchdog := time.AfterFunc(byteWatchdog, cancel)
	code := exit.Code(invoked(ctx, devNull(t), &stderr, byteArgs(t, "https://"+b.Addr(), out)...))
	if !watchdog.Stop() {
		t.Fatalf("the run was still going %v in; exit %d, stderr %q", byteWatchdog, code, stderr.String())
	}
	log := b.Log()

	d, err := capdir.Open(out)
	switch {
	case err == nil:
		defer d.Close()
	case code == int(exit.Usage):
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused run left its output (%v)", err)
		}
		return ""
	default:
		t.Fatalf("exit %d, and the output does not read back: %v (stderr %q)", code, err, stderr.String())
	}
	if !slices.Contains([]int{0, 3, 4, 10, 11, 12}, code) || d.Capture.Exit != code ||
		code == 4 && (d.Capture.Stop != capdir.StopPolicy || !policyCaused(t, d)) {
		t.Fatalf("exit %d, capture.json exit %d, stop %q; want them equal, and the end of a run against a BMC (stderr %q)",
			code, d.Capture.Exit, d.Capture.Stop, stderr.String())
	}
	if len(log) > 2*byteMaxRequests+8 {
		t.Fatalf("the stub read %d requests under a cap of %d", len(log), byteMaxRequests)
	}
	for _, l := range d.Requests {
		if l.Body == nil {
			continue
		}
		if l.Body.Len > byteMaxBody {
			t.Fatalf("line %d kept a body of %d bytes, over the cap of %d", l.Seq, l.Body.Len, byteMaxBody)
		}
		if _, err := d.Body(l); err != nil {
			t.Fatalf("line %d: its body does not read back: %v", l.Seq, err)
		}
	}
	onlyAllowed(t, log)
	paced(t, log)
	loggedOutOf(t, run, log, d)
	unquoted(t, stderr.String(), d)
	return d.Capture.Stop
}

// policyCaused says whether d's lines show why a run would stop at the policy stop: a root the strict reader refuses
// or past the cap, a request refused by policy, or a login's token too short or too long to key on.
func policyCaused(t *testing.T, d *capdir.Dir) bool {
	t.Helper()
	root := slices.IndexFunc(d.Requests, func(l capdir.Request) bool { return l.URL == "/redfish/v1/" && l.Status != 0 })
	for i, l := range d.Requests {
		switch {
		case l.Error == "refused by policy":
			return true
		case i == root:
			body, err := d.Body(l)
			if l.Error == fmt.Sprintf("body over %d bytes", byteMaxBody) || err == nil && redfish.Refused(body) {
				return true
			}
		case l.Method == "POST":
			for _, h := range l.RespHeaders {
				n, ok := strings.CutPrefix(h[1], "<redacted:")
				if v, err := strconv.Atoi(strings.TrimSuffix(n, ">")); strings.EqualFold(h[0], "X-Auth-Token") && ok &&
					err == nil && (v < 16 || v > 4<<10) {
					return true
				}
			}
		}
	}
	return false
}

// onlyAllowed holds when every request was a GET, a login POST to one collection, or a DELETE of a direct child
// of that collection after a login.
func onlyAllowed(t *testing.T, log []stubbmc.Entry) {
	t.Helper()
	collection := ""
	for i, e := range log {
		switch e.Method {
		case "GET":
		case "POST":
			if collection == "" {
				collection = e.Target
			}
			if e.Target != collection || !strings.HasPrefix(e.Target, "/redfish/v1/") {
				t.Fatalf("request %d: POST %s, not the one session collection %s", i+1, e.Target, collection)
			}
		case "DELETE":
			child, ok := strings.CutPrefix(e.Target, strings.TrimSuffix(collection, "/")+"/")
			if collection == "" || !ok || child == "" || strings.ContainsAny(child, "/?#") {
				t.Fatalf("request %d: DELETE %s, which no login named a session of %q", i+1, e.Target, collection)
			}
		default:
			t.Fatalf("request %d: %s %s", i+1, e.Method, e.Target)
		}
	}
}

// paced holds when no request reached the stub sooner than the interval after the one before, but the resend
// on a new connection a reused one allows.
func paced(t *testing.T, log []stubbmc.Entry) {
	t.Helper()
	for i := 1; i < len(log); i++ {
		e, prev := log[i], log[i-1]
		resend := e.Method == prev.Method && e.Target == prev.Target && e.ConnID != prev.ConnID
		if gap := e.Arrived.Sub(prev.Arrived); !resend && gap < byteInterval {
			t.Fatalf("request %d, %s %s, came %v after the one before, under the interval %v", i+1, e.Method, e.Target,
				gap, byteInterval)
		}
	}
}

// loggedOutOf holds when every session the run certainly took had its DELETE sent or tried: a login answered
// whole with a token and a Location, or any request after a login carrying a token.
func loggedOutOf(t *testing.T, run byteRun, log []stubbmc.Entry, d *capdir.Dir) {
	t.Helper()
	tried := func(target string) bool {
		return slices.ContainsFunc(d.Requests, func(l capdir.Request) bool {
			return l.Method == "DELETE" && (target == "" || l.URL == target)
		})
	}
	scripted := func(i int) bool { return run.answers[i+1].way != byStub }
	for i, e := range log {
		if e.Method != "POST" || e.Target != coll {
			continue
		}
		reused := false // a connection an earlier scripted answer went on may hold bytes of it
		for j := range i {
			reused = reused || scripted(j) && log[j].ConnID == e.ConnID
		}
		session := session1
		if scripted(i) {
			session = run.answers[i+1].session
		}
		if !reused && session != "" && !tried(session) {
			t.Fatalf("request %d, the login, was answered with session %s, which no DELETE was tried of", i+1, session)
		}
	}
	posted := false
	for i, e := range log {
		posted = posted || e.Method == "POST"
		if _, ok := header(e, "X-Auth-Token"); ok && posted && !tried("") {
			t.Fatalf("request %d carried a session's token, and no DELETE was tried", i+1)
		}
	}
}

// unquoted holds when neither stderr nor a line's error holds the mark.
func unquoted(t *testing.T, stderr string, d *capdir.Dir) {
	t.Helper()
	for _, l := range d.Requests {
		if strings.Contains(l.Error, bmcMark) {
			t.Fatalf("line %d's error quotes the BMC: %q", l.Seq, l.Error)
		}
	}
	if strings.Contains(stderr, bmcMark) {
		t.Fatalf("stderr quotes the BMC: %q", stderr)
	}
}
