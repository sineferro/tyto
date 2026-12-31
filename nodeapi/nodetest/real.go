// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/nodeapi"
)

// Tyto is a tyto whose nodes are run. It may be of another release than this package.
type Tyto struct {
	Program string // tyto itself, which is asked to check a roost
	Roost   string // its test roost
	// Serve runs a node of a platform of Roost for as long as the test does, with more arguments after the platform's name and
	// environ added to its environment, and gives the addresses of its operator API and of its Redfish.
	Serve          func(t testing.TB, environ []string, platform ...string) (admin, redfish string)
	Token          func() string // that of the operator API
	User, Password string        // a login of the BMC
}

// Real holds nodes of a tyto to all that this package says of one, and the client to what they answer.
func Real(t *testing.T, of Tyto) {
	// on is a rig of a new node, whose platform has the feed.
	on := func(t *testing.T, platform ...string) Rig {
		admin, _ := of.Serve(t, nil, platform...)
		return Rig{Node: of.dial(t, admin), Pass: time.Sleep, Feed: "feed-a", Link: "card1", Other: "card2"}
	}
	for _, s := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"the client reads its answers", of.contract},
		{"behaves", func(t *testing.T) { Behaves(t, func(t *testing.T) Rig { return on(t, "riser") }) }},
		{"takes a value from outside", func(t *testing.T) {
			TakesInputs(t, on(t, "levels", "--bundle", "b1", "--roost", InputRoost(t, of.Program, of.Roost)), Input, InletInput)
		}},
		{"tells a reader less", of.reader},
		{"takes a choice", func(t *testing.T) {
			TakesChoice(t, on(t, "levels", "--bundle", "b1", "--roost", ChoiceRoost(t, of.Program, of.Roost)), Choice)
		}},
		{"takes another part", func(t *testing.T) { TakesReplacement(t, on(t, CardPlatform, "--bundle", "b1"), Card, CardPort) }},
		{"takes other numbers", func(t *testing.T) {
			TakesNumbers(t, on(t, CardPlatform, "--bundle", "b1", "--roost", CardRoost(t, of.Roost)), Card, CardPort, CardAt)
		}},
		{"judges numbers", func(t *testing.T) { JudgesNumbers(t, on(t, CardPlatform, "--bundle", "b1"), Card, CardPort) }},
		{"a GUID follows its address", func(t *testing.T) {
			GUIDFollows(t, on(t, CardPlatform, "--bundle", "b1"), Card, CardPort)
		}},
		{"takes a cable", func(t *testing.T) { TakesCable(t, on(t, CablePlatform, "--bundle", "b1"), CablePort) }},
		{"takes a part out", func(t *testing.T) { TakesPart(t, on(t, "riser")) }},
		{"takes its BMC out", func(t *testing.T) { TakesBMC(t, on(t, "levels", "--bundle", "b1")) }},
		{"takes a condition", func(t *testing.T) {
			TakesCondition(t, on(t, ConditionPlatform, "--roost", ConditionRoost(t, of.Program, of.Roost)), Detector)
		}},
		{"takes alarms", func(t *testing.T) { TakesAlarms(t, on(t, AlarmPlatform), Alarm) }},
		{"moves to another level", func(t *testing.T) { MovesLevel(t, on(t, "levels", "--bundle", "b1"), "b2") }},
		{"restores behind a request", of.restore},
		{"takes feeds", func(t *testing.T) {
			TakesFeeds(t, on(t, "levels", "--bundle", "b1", "--roost", SupplyRoost(t, of.Program, of.Roost)), FeedSupplies)
		}},
	} {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			s.run(t)
		})
	}
}

func (of Tyto) dial(t *testing.T, admin string) *nodeapi.Client {
	t.Helper()
	c, err := nodeapi.Dial(admin, of.Token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (of Tyto) reader(t *testing.T) {
	const readers = "a-token-that-may-only-read"
	admin, _ := of.Serve(t, []string{"TYTO_ADMIN_READ_TOKEN=" + readers}, "levels", "--bundle", "b1")
	c := of.dial(t, admin)
	c.Reader = func(context.Context) string { return readers }
	TellsAReaderLess(t, Rig{Node: c, Pass: time.Sleep, Feed: "feed-a"})
	if clocks, err := c.ControllerClocksAsReader(t.Context()); err != nil || len(clocks) == 0 {
		t.Errorf("a reader gets the clocks %v, %v", clocks, err)
	}
	c.Reader = func(context.Context) string { return "another-token-than-that" }
	if _, err := c.ReadAsReader(t.Context(), "status", ""); err != nodeapi.ErrToken {
		t.Errorf("with another token it is %v", err)
	}
}

func (of Tyto) restore(t *testing.T) {
	admin, redfish := of.Serve(t, nil, SlowPlatform, "--roost", SlowRoost(t, of.Roost))
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // a node signs its own
	defer transport.CloseIdleConnections()
	get := func(path string, sent func()) error {
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) { sent() }})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+redfish+path, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth(of.User, of.Password)
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, resp.Body)
		return errors.Join(err, resp.Body.Close())
	}
	slow := make(chan error, 1)
	occupy := func(time.Duration) {
		sent := make(chan struct{})
		// On a connection that is there already, or its handshake would come between.
		if err := get("/redfish/v1", func() {}); err != nil {
			t.Fatal(err)
		}
		go func() { slow <- get("/redfish/v1/Systems?$select=Id", func() { close(sent) }) }()
		<-sent
		// Nothing says that the node has read it, but it answers this one, which came later and by a new connection.
		if err := get("/redfish/v1", func() {}); err != nil {
			t.Fatal(err)
		}
	}
	RestoresBehindARequest(t, Rig{Node: of.dial(t, admin), Pass: time.Sleep, Feed: "feed-a", Link: "card1"}, occupy)
	if err := <-slow; err != nil {
		t.Errorf("the request that it waited for: %v", err)
	}
}

func (of Tyto) contract(t *testing.T) {
	admin, _ := of.Serve(t, nil, "levels", "--bundle", "b1")
	c, ctx := of.dial(t, admin), t.Context()
	if s, err := c.Status(ctx); err != nil || s.Seed == "" || s.Roost == "" || !json.Valid(s.Validity) {
		t.Errorf("Status: %+v, %v", s, err)
	}
	now, err := c.Clock(ctx)
	if err != nil || now.Now.IsZero() || now.Scale != 1 {
		t.Errorf("Clock: %+v, %v", now, err)
	}
	if clocks, err := c.ControllerClocks(ctx); err != nil || len(clocks) == 0 || clocks[0].Controller == "" ||
		clocks[0].Now.Sub(now.Now).Abs() > time.Hour {
		t.Errorf("ControllerClocks: %+v, %v", clocks, err)
	}
	before, err := c.Machine(ctx)
	if err != nil || before.State["node.power"].Text != "main" {
		t.Errorf("Machine: %+v, %v", before, err)
	}
	if err := c.Do(ctx, nodeapi.Act{Name: "machine-ac-loss", Body: map[string]string{"feed": "feed-a"}}); err != nil {
		t.Errorf("Do: %v", err)
	}
	changes, err := c.Changes(ctx, before.Seq)
	if err != nil || !changes.Whole || changes.Life != before.Life || !slices.ContainsFunc(changes.Changes, func(
		v nodeapi.Change) bool {
		return v.Key == "node.power" && v.Value.Text == "ac-off" && v.Seq > before.Seq && v.Seq <= changes.Seq
	}) {
		t.Errorf("Changes: %+v, %v", changes, err)
	}

	due := now.Now.Add(time.Hour).UTC()
	entry, err := c.Schedule(ctx, due, nodeapi.Act{Name: "machine-ac-restore", Body: map[string]string{"feed": "feed-a"}})
	if err != nil || !entry.Due.Equal(due) {
		t.Errorf("Schedule: %+v, %v", entry, err)
	}
	entries, err := c.Entries(ctx)
	if err != nil || len(entries) != 1 || entries[0].ID != entry.ID || entries[0].Act != entry.Act ||
		entries[0].State != nodeapi.Pending || !entries[0].Due.Equal(due) {
		t.Errorf("Entries: %+v, %v", entries, err)
	}
	if err := c.Cancel(ctx, entry.ID); err != nil {
		t.Errorf("Cancel: %v", err)
	}
	if r, ok := c.Cancel(ctx, entry.ID).(*nodeapi.Refusal); !ok || *r != (nodeapi.Refusal{Status: 409, Reason: "not-pending"}) {
		t.Errorf("Cancel twice: %+v", r)
	}

	stranger, err := nodeapi.Dial(admin, func() string { return "another-token-than-that" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stranger.Clock(ctx); err != nodeapi.ErrToken {
		t.Errorf("with another token: %v", err)
	}
	of.wrong(t, admin)
}

// wrong holds Status.Wrong to the validity that the node's own document has. Wrong passes over what a node does not say, so a
// member of another name there would hide all that goes wrong.
func (of Tyto) wrong(t *testing.T, admin string) {
	host, transport, err := nodeapi.Transport(admin)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+host+"/admin/v1/openapi.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+of.Token())
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc struct {
		Components struct {
			Schemas struct {
				RunValidity struct{ Properties map[string]json.RawMessage }
			}
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	each := map[string]int{}
	for name := range doc.Components.Schemas.RunValidity.Properties {
		each[name] = 1
	}
	validity, err := json.Marshal(each)
	if err != nil {
		t.Fatal(err)
	}
	counts := slices.Sorted(maps.Keys(nodeapi.Status{Validity: validity}.Wrong()))
	if want := []string{"failures", nodeapi.ScheduleFailed, "solCharactersLost"}; !slices.Equal(counts, want) {
		t.Errorf("of the validity of a node %q count what went wrong, want %q", counts, want)
	}
}
