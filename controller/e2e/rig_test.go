// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

const (
	sessionsPath = "/redfish/v1/SessionService/Sessions"
	systemsPath  = "/redfish/v1/Systems"
	failsafe     = 10 * time.Second
)

var (
	admin  = controller.Account{UserName: "operator-a", Password: "pw-a-0123", RoleID: "Administrator"}
	admin2 = controller.Account{UserName: "operator-c", Password: "pw-c-8901", RoleID: "Administrator"}
	viewer = controller.Account{UserName: "watcher-b", Password: "pw-b-4567", RoleID: "ReadOnly"}
)

func form(status int, body string, header ...string) controller.Answer {
	a := controller.Answer{Status: status, Body: []byte(body)}
	for i := 0; i+1 < len(header); i += 2 {
		a.Header = append(a.Header, wire.Header{Name: header[i], Value: header[i+1]})
	}
	return a
}

const (
	alphanumeric = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	hexDigits    = "0123456789abcdef"
)

// sessionRules are the answers and limits a test controller's sessions run on.
type sessionRules struct {
	Cap              int
	Timeout          time.Duration
	Unauthorized     controller.Answer
	LoginRefused     controller.Answer
	Refused          controller.Answer
	NotFound         controller.Answer
	Malformed        controller.Answer
	Forbidden        controller.Answer
	Logout           controller.Answer
	Session          profile.Named
	Token            profile.Token
	Collection       []byte
	UnauthorizedPath string
	DeleteOwnAccount bool
	AccountsByName   bool
}

// sessionsFrom are the sessions of a controller whose accounts and rules are given, and whose timeout is the capture's
// where from holds one.
func sessionsFrom(seed []byte, accounts []controller.Account, r sessionRules, from ...controller.Recorded) controller.Sessions {
	ps := profileOf(r)
	for _, src := range from {
		if d, ok := controller.CapturedTimeout(src); ok {
			ps.Timeout = profile.Value[time.Duration]{V: d, From: profile.Capture}
		}
	}
	return controller.Sessions{Seed: seed, Accounts: accounts, Profile: ps, UnauthorizedPath: r.UnauthorizedPath}
}

// Two families' worth of rules, every value distinct, so a constant in the code cannot pass for either.
var (
	rulesA = sessionRules{
		Cap: 3, Timeout: 1800 * time.Second,
		Unauthorized: form(401, `{"error":"unauthorized-a"}`, "OData-Version", "4.0", "OData-Version", "4.0",
			"WWW-Authenticate", `Sigil realm="realm-a"`),
		LoginRefused: form(401, `{"error":"login-a"}`, "OData-Version", "4.0"),
		Refused:      form(503, "", "Retry-After", "7"),
		NotFound:     form(404, "<html>gone-a</html>", "Content-Type", "text/html"),
		Malformed:    form(400, `{"error":"malformed-a"}`),
		Forbidden:    form(403, ""),
		Logout:       form(200, `{"logout":"a"}`, "Content-Type", "application/json"),
		Session:      profile.Named{Type: "#Session.v1_9_0.Session", Name: "Session A"},
		Token:        profile.Token{Alphabet: alphanumeric, Length: 20},
		Collection:   []byte(`{"@odata.type":"#SessionCollection.SessionCollection","Name":"Sessions A"}`),
	}
	rulesB = sessionRules{
		Cap: 5, Timeout: 600 * time.Second,
		Unauthorized: form(401, "", "WWW-Authenticate", "Basic"),
		LoginRefused: form(401, `{"error":"login-b"}`),
		Refused:      form(429, `{"error":"full-b"}`, "Retry-After", "3"),
		NotFound:     form(404, `{"error":"gone-b"}`),
		Malformed:    form(400, `{"error":"malformed-b"}`, "Content-Type", "application/json"),
		Forbidden:    form(403, `{"error":"forbidden-b"}`),
		Logout:       form(204, ""),
		Session:      profile.Named{Type: "#Session.v1_9_0.Session", Name: "Session B"},
		Token:        profile.Token{Alphabet: hexDigits, Length: 32},
		Collection:   []byte(`{"Name":"Sessions B","@odata.id":"` + sessionsPath + `","Description":"b"}`),
	}
)

type captured map[string]controller.Resource

func (c captured) Captured(path string) (controller.Resource, bool) {
	r, ok := c[path]
	return r, ok
}

func (captured) Query(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (captured) Example(profile.Form) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (captured) Head() []wire.Header { return nil }

func ok200(body string) controller.Resource {
	return controller.Resource{Status: 200, Header: []wire.Header{{Name: "OData-Version", Value: "4.0"}}, Body: []byte(body)}
}

// treeWithService is treeWith(420) with the SessionService answer replaced, or removed when service is nil.
func treeWithService(service *controller.Resource) captured {
	tree := treeWith(420)
	delete(tree, "/redfish/v1/SessionService")
	if service != nil {
		tree["/redfish/v1/SessionService"] = *service
	}
	return tree
}

// treeWith is a captured tree whose SessionService holds timeout seconds; a negative timeout captures no
// SessionService. Its session collection lists the crawler's own session, dead once the capture ended.
func treeWith(timeout int) captured {
	tree := captured{
		"/redfish/v1": ok200(`{"@odata.id":"/redfish/v1","Systems":{"@odata.id":"/redfish/v1/Systems"},` +
			`"Links":{"Sessions":{"@odata.id":"` + sessionsPath + `"}}}`),
		systemsPath: ok200(`{"@odata.id":"/redfish/v1/Systems","Members":[],"Members@odata.count":0}`),
		sessionsPath: ok200(`{"@odata.id":"` + sessionsPath + `","Members":[{"@odata.id":"` + sessionsPath +
			`/SYNTHSESSION01"}],"Members@odata.count":1}`),
		sessionsPath + "/SYNTHSESSION01": ok200(`{"@odata.id":"` + sessionsPath + `/SYNTHSESSION01","Id":"SYNTHSESSION01"}`),
	}
	if timeout >= 0 {
		tree["/redfish/v1/SessionService"] = ok200(`{"@odata.id":"/redfish/v1/SessionService","ServiceEnabled":true,` +
			`"SessionTimeout":` + strconv.Itoa(timeout) + `,"Sessions":{"@odata.id":"` + sessionsPath + `"}}`)
	}
	return tree
}

// rig drives one controller on a driven clock.
type rig struct {
	t   *testing.T
	sim *controller.Sim
	clk *clock.Driven
}

func rigged(t *testing.T, rules sessionRules, tree captured, seed string) *rig {
	t.Helper()
	return riggedWith(t, rules, tree, seed)
}

func riggedWith(t *testing.T, rules sessionRules, tree captured, seed string, opts ...controller.Option) *rig {
	t.Helper()
	clk := clock.NewDriven(epoch)
	sim, err := controller.New(tree, direct, null.New(clk), clk, append([]controller.Option{controller.WithSessions(
		sessionsFrom([]byte(seed), []controller.Account{admin, admin2, viewer}, rules, tree))},
		opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, sim: sim, clk: clk}
}

// relaying routes each path owns names to rl.
func relaying(owns func(path string) bool, rl controller.Relayer) controller.Option {
	return controller.WithRelays(func(path string) controller.Relayer {
		if owns(path) {
			return rl
		}
		return nil
	})
}

// relaySpy relays to a scripted controller, which records each request as it reached the relay, while it is not
// shut.
type relaySpy struct {
	*controllertest.Controller
	shut bool
}

func (s relaySpy) Open(machine.Instant) bool { return !s.shut }

func (relaySpy) NotReady() []byte { return nil }

func (relaySpy) Queries() profile.Queries { return profile.Queries{} }

func (relaySpy) Owner() *controller.Sim { return nil }

func (s relaySpy) Relay(ctx context.Context, r *controller.Request, _ controller.View) controller.Answer {
	return s.Do(ctx, r)
}

func (s relaySpy) Failure(path string, status int, _ controller.View) controller.Answer {
	return controller.Answer{Status: status, Body: []byte("relayed failure at " + path)}
}

// spied is a rig whose relay owns the paths owned names, answering 200 "relayed" through a spy, and the spy.
func spied(t *testing.T, rules sessionRules, seed string, owned ...string) (*rig, relaySpy) {
	t.Helper()
	spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
		return controller.Answer{Status: 200, Body: []byte("relayed")}
	})}
	r := riggedWith(t, rules, treeWith(420), seed, relaying(func(p string) bool {
		return slices.Contains(owned, p)
	}, spy))
	return r, spy
}

func (r *rig) do(method, path, body string, h ...wire.Header) controller.Answer {
	r.t.Helper()
	return r.sim.Do(context.Background(), &controller.Request{Method: method, Path: path, Header: h, Body: []byte(body)})
}

func basicFor(a controller.Account) wire.Header {
	return basicRaw(a.UserName + ":" + a.Password)
}

func basicRaw(userPass string) wire.Header {
	return wire.Header{Name: "Authorization", Value: "Basic " + base64.StdEncoding.EncodeToString([]byte(userPass))}
}

func bearing(token string) wire.Header { return wire.Header{Name: "X-Auth-Token", Value: token} }

func loginBody(a controller.Account) string {
	b, _ := json.Marshal(map[string]string{"UserName": a.UserName, "Password": a.Password})
	return string(b)
}

// login creates a session for a and returns its token and Location, failing the test unless it was created.
func (r *rig) login(a controller.Account) (token, location string) {
	r.t.Helper()
	got := r.do("POST", sessionsPath, loginBody(a))
	token, location = valueOf(got, "X-Auth-Token"), valueOf(got, "Location")
	if got.Status != 201 || token == "" || location == "" {
		r.t.Fatalf("create for %s = %d %v %q, want 201 with a token and a Location", a.UserName, got.Status, got.Header,
			got.Body)
	}
	return token, location
}

// values is every value of the header name, in order.
func values(a controller.Answer, name string) []string {
	var vs []string
	for _, h := range a.Header {
		if strings.EqualFold(h.Name, name) {
			vs = append(vs, h.Value)
		}
	}
	return vs
}

func valueOf(a controller.Answer, name string) string {
	if vs := values(a, name); len(vs) == 1 {
		return vs[0]
	}
	return ""
}

// isForm reports whether got is want exactly: status, every header in order, and body.
func isForm(got, want controller.Answer) bool {
	return got.Status == want.Status && reflect.DeepEqual(got.Header, want.Header) && string(got.Body) == string(want.Body)
}

func (r *rig) wantForm(what string, got, want controller.Answer) {
	r.t.Helper()
	if !isForm(got, want) {
		r.t.Errorf("%s = %d %v %q, want %d %v %q", what, got.Status, got.Header, got.Body, want.Status, want.Header,
			want.Body)
	}
}

func (r *rig) wantReads(what, token string) {
	r.t.Helper()
	if got := r.do("GET", systemsPath, "", bearing(token)); got.Status != 200 {
		r.t.Errorf("%s: GET with its token = %d %q, want 200", what, got.Status, got.Body)
	}
}

// listed reads the session collection with h and returns its member paths and count.
func (r *rig) listed(h wire.Header) (members []string, count int) {
	r.t.Helper()
	got := r.do("GET", sessionsPath, "", h)
	var c struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
		Count *int `json:"Members@odata.count"`
	}
	if err := json.Unmarshal(got.Body, &c); got.Status != 200 || err != nil || c.Count == nil {
		r.t.Fatalf("GET the session collection = %d %q (%v), want 200 and a collection", got.Status, got.Body, err)
	}
	for _, m := range c.Members {
		members = append(members, m.ID)
	}
	return members, *c.Count
}

// wireDate is the Date header an answer made at at carries.
func wireDate(at time.Time) wire.Header {
	return wire.Header{Name: "Date", Value: at.UTC().Format(http.TimeFormat)}
}

func twoXX(status int) bool { return status >= 200 && status < 300 }

// wantStatus fails unless got answers with status want; what is the request, as a format and its arguments.
func wantStatus(t *testing.T, got controller.Answer, want int, what string, args ...any) {
	t.Helper()
	if got.Status != want {
		t.Errorf("%s = %d %q, want %d", fmt.Sprintf(what, args...), got.Status, got.Body, want)
	}
}

// wantDurable fails unless err refuses a restore as one the controller could not have saved.
func wantDurable(t *testing.T, err error, what string, args ...any) {
	t.Helper()
	if !errors.Is(err, controller.ErrDurable) {
		t.Errorf("%s = %v, want ErrDurable", fmt.Sprintf(what, args...), err)
	}
}

func pairsOf(hs []wire.Header) [][]string {
	var out [][]string
	for _, h := range hs {
		out = append(out, []string{h.Name, h.Value})
	}
	return out
}

// profileOf is r as the profile gives a family's session rules.
func profileOf(r sessionRules) profile.Sessions {
	val := func(a controller.Answer) profile.Value[profile.Answer] {
		return profile.Value[profile.Answer]{V: profile.Answer{Status: a.Status, Headers: pairsOf(a.Header),
			Body: string(a.Body)}, From: profile.Manual}
	}
	return profile.Sessions{Cap: profile.Value[int]{V: r.Cap, From: profile.Manual},
		Timeout:      profile.Value[time.Duration]{V: r.Timeout, From: profile.Manual},
		Unauthorized: val(r.Unauthorized), LoginRefused: val(r.LoginRefused), Full: val(r.Refused),
		NotFound: val(r.NotFound), Malformed: val(r.Malformed), Forbidden: val(r.Forbidden), Logout: val(r.Logout),
		Session:          profile.Value[profile.Named]{V: r.Session, From: profile.Manual},
		Token:            profile.Value[profile.Token]{V: r.Token, From: profile.Manual},
		DeleteOwnAccount: profile.Value[bool]{V: r.DeleteOwnAccount, From: profile.Manual},
		AccountsByName:   profile.Value[bool]{V: r.AccountsByName, From: profile.Manual},
		Collection:       profile.Value[string]{V: string(r.Collection), From: profile.Manual}}
}

// answerOf is the answer a profile gives.
func answerOf(a profile.Value[profile.Answer]) controller.Answer {
	var head []wire.Header
	for _, h := range a.V.Headers {
		head = append(head, wire.Header{Name: h[0], Value: h[1]})
	}
	return controller.Answer{Status: a.V.Status, Header: head, Body: []byte(a.V.Body)}
}
