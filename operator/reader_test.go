// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

const (
	reading      = "a-token-that-may-only-read"
	otherReading = "another-token-that-may-only-read"
)

// readable are the calls that a token which may only read is enough for. A call belongs here once someone has looked at what
// its answer can hold: it changes nothing, and no secret is in what such a token is told.
var readable = []string{"alarm", "alarms", "attestation-root", "clock", "controller-clocks", "graphql", "ipmi-requests",
	"machine", "machine-changes", "machine-identity-read", "machine-power", "machine-presentation", "machine-structure",
	"protocol-faults", "redfish-requests", "requests", "status", "updates"}

// twoReaders are the tokens of a node that two others may read.
func twoReaders() operator.Tokens {
	return operator.Tokens{Admin: secret, Readers: []string{reading, otherReading}}
}

func TestReaderCalls(t *testing.T) {
	t.Parallel()
	var open []string
	reads := map[string]bool{}
	for _, r := range registered(t) {
		if r.Readers {
			open = append(open, r.ID)
		}
		reads[r.ID] = r.Method == http.MethodGet
	}
	if slices.Sort(open); !slices.Equal(open, readable) {
		t.Errorf("a token that may only read is enough for %q, want %q", open, readable)
	}
	for _, id := range []string{"snapshot", "snapshot-taken", "schedule"} {
		if !reads[id] || slices.Contains(open, id) {
			t.Errorf("%s is no GET, or is a reader's: want it the admin's alone", id)
		}
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string
			Reader      *bool `json:"x-read-only-token"`
			Responses   map[string]struct{ Description string }
		}
	}
	testkit.Must(t, json.Unmarshal(document(t, fullBackend(new(int))), &doc))
	for _, item := range doc.Paths {
		for _, op := range item {
			want := slices.Contains(readable, op.OperationID)
			no, refuses := op.Responses["403"]
			if op.Reader == nil || *op.Reader != want || refuses == want ||
				refuses && !strings.Contains(no.Description, "`read-only`") {
				t.Errorf("the document has %s for a reader: %v, with the 403 %q; want %t", op.OperationID, op.Reader,
					no.Description, want)
			}
		}
	}
}

// overHTTP sends body from a client of its own and gives the answer's status, type and body.
func overHTTP(t *testing.T, base, method, path, token, body string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	testkit.Must(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	testkit.Must(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	testkit.Must(t, err)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(got)
}

// firstLine is the first line of the answer to a request that says it has a body of length bytes and waits to be asked for it.
func firstLine(t *testing.T, addr, method, path, token string, length int64) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	testkit.Must(t, err)
	defer c.Close()
	testkit.Must(t, c.SetDeadline(time.Now().Add(time.Minute)))
	fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n",
		method, path, token, length)
	line, err := bufio.NewReader(c).ReadString('\n')
	testkit.Must(t, err)
	return strings.TrimSpace(line)
}

func TestReaderToken(t *testing.T) {
	t.Parallel()
	const refusal = "{\"reason\":\"read-only\"}\n"
	for name, of := range map[string]func(*int) operator.Backend{"a modelled node": fullBackend,
		"a node that replays": replaying} {
		t.Run(name+" answers each read, and each other call with a 403 that changes nothing", func(t *testing.T) {
			var called int
			b := of(&called)
			_, regs := operator.Registrations(twoReaders, b, func([]func()) {})
			srv := httptest.NewServer(operator.Handler(twoReaders, b))
			defer srv.Close()
			addr := srv.Listener.Addr().String()
			refused := 0
			for _, r := range regs {
				body := sampleOf(t, r.Method, r.Path)
				path := r.Path
				if r.ID == "snapshot-taken" {
					path += "?name=a"
				}
				for _, token := range []string{reading, otherReading} {
					called = 0
					code, kind, got := overHTTP(t, srv.URL, r.Method, path, token, body)
					if r.Readers {
						if code != 200 {
							t.Errorf("%s with a reader's token = %d, want it answered", r.ID, code)
						}
						continue
					}
					refused++
					if code != 403 || kind != "application/json" || got != refusal || called != 0 {
						t.Errorf("%s with a reader's token = %d %q %q after %d calls, want 403 with read-only and none", r.ID,
							code, kind, got, called)
					}
				}
				if r.Max > 0 && !r.Readers {
					for _, length := range []int64{1, r.Max + 1} {
						line := firstLine(t, addr, r.Method, r.Path, reading, length)
						if !strings.HasPrefix(line, "HTTP/1.1 403 ") {
							t.Errorf("%s of %d bytes = %q, want the 403 with no body asked for", r.ID, length, line)
						}
					}
				}
				called = 0
				if code, _, _ := overHTTP(t, srv.URL, r.Method, path, reading+"x", body); code != 401 || called != 0 {
					t.Errorf("%s with no token of the node's = %d after %d calls, want 401 and none", r.ID, code, called)
				}
			}
			if refused == 0 {
				t.Fatal("no call was refused")
			}
			if code, _, _ := overHTTP(t, srv.URL, "GET", "/admin/v1/openapi.json", reading, ""); code != 200 {
				t.Errorf("the document with a reader's token = %d, want 200", code)
			}
			if code, _, _ := overHTTP(t, srv.URL, "GET", "/admin/v1/nothing", reading, ""); code != 404 {
				t.Errorf("a path that is none with a reader's token = %d, want 404", code)
			}
			if code, _, _ := overHTTP(t, srv.URL, "DELETE", "/admin/v1/status", reading, ""); code != 405 {
				t.Errorf("a method that is none with a reader's token = %d, want 405", code)
			}
		})
	}
	t.Run("a token that is taken out ends, and the others go on", func(t *testing.T) {
		tokens := twoReaders()
		h := operator.Handler(func() operator.Tokens { return tokens }, fullBackend(new(int)))
		status := func(token string) int { return ask(h, "GET", "/admin/v1/status", "Bearer "+token).Code }
		tokens.Readers = []string{otherReading}
		if first, second, admin := status(reading), status(otherReading), status(secret); first != 401 || second != 200 ||
			admin != 200 {
			t.Errorf("without the first, the readers are answered %d and %d and the admin %d; want 401, 200, 200", first, second,
				admin)
		}
		tokens.Readers = nil
		if last := status(otherReading); last != 401 {
			t.Errorf("without any, the last reader is answered %d, want 401", last)
		}
	})
	t.Run("the node's own acts, and those on its schedule, are the admin's whoever reads", func(t *testing.T) {
		acts := 0
		h := operator.Handler(twoReaders, operator.Backend{ReadGuard: guard, Act: func(machine.Act) machine.Result {
			acts++
			return machine.Result{Outcome: machine.Applied}
		}})
		code, _, err := operator.Do(h, "machine-ac-loss", []byte(`{"feed":"feed-a"}`))
		if code != 204 || err != nil || acts != 1 {
			t.Errorf("the node's own act = %d, %v, made %d times; want 204 and once", code, err, acts)
		}
	})
}

// A setting can be a password, an image's address can have one, and the seed gives the tokens of sessions. None of them is told
// to a token that may only read, wherever it stands, and all are to the admin's.
func TestReaderIsToldNoSecret(t *testing.T) {
	t.Parallel()
	const hidden, shown = "MARKED", "plainly-told"
	keys := []string{"host.staged.AdminPassword", "host.setting.AdminPassword", "host.media.cd"}
	state := func() []bodies.MachineValue {
		out := []bodies.MachineValue{{Key: "host.power", Value: new(shown)}}
		for _, k := range keys {
			out = append(out, bodies.MachineValue{Key: k, Value: new(hidden)})
		}
		return out
	}()
	b := fullBackend(new(int))
	b.Seed = "0a1b" + hidden
	b.Validity = func() operator.Validity {
		return operator.Validity{Pins: []pins.Pin{{Target: pins.Target{Controller: "bmc", Path: "/" + shown},
			Value: json.RawMessage(`"` + hidden + `"`)}}}
	}
	rows := []belief.Report{{Controller: "bmc", Differs: []belief.Differ{
		{Key: "host.power", Truth: new(shown), Belief: new(shown)},
		{Key: keys[0], Truth: new(hidden), Belief: new(hidden)}}}}
	b.Desync = told{rows}
	b.Machine = func() bodies.MachineState { return bodies.MachineState{State: state} }
	b.Structure = func() operator.MachineStructure {
		return operator.MachineStructure{MachineState: bodies.MachineState{State: state}}
	}
	b.Changes = func(uint64) bodies.MachineChanges {
		var out bodies.MachineChanges
		for _, v := range state {
			out.Changes = append(out.Changes, bodies.MachineChange{MachineValue: v})
		}
		return out
	}
	h := operator.Handler(twoReaders, b)
	for path, withheld := range map[string]int{"status": 0, "machine": len(keys), "machine/structure": len(keys),
		"machine/changes": len(keys)} {
		for range 2 { // the admin is told all of it after a reader too
			w := ask(h, "GET", "/admin/v1/"+path, "Bearer "+reading)
			if got := w.Body.String(); w.Code != 200 || strings.Contains(got, hidden) || !strings.Contains(got, shown) ||
				strings.Count(got, `"validity":"withheld"`) != withheld {
				t.Errorf("%s tells a reader %d %s, want no %s, what is no secret, and %d values withheld", path, w.Code, got,
					hidden, withheld)
			}
			w = ask(h, "GET", "/admin/v1/"+path, "Bearer "+secret)
			if got := w.Body.String(); !strings.Contains(got, `"seed":"0a1b`+hidden) == (path != "machine") ||
				!strings.Contains(got, `:"`+hidden+`"`) || strings.Contains(got, "withheld") {
				t.Errorf("%s tells the admin %s, want all of it", path, got)
			}
		}
	}
}

// told is a node's desync that reports rows.
type told struct{ rows []belief.Report }

func (told) Arm(string, belief.Arm) (int, error) { return 1, nil }
func (told) Clear(int) error                     { return nil }
func (told) ClearAll()                           {}
func (d told) Report() []belief.Report           { return d.rows }
