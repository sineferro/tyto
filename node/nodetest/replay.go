// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/operator"
)

// Replay is a client of a node's Redfish listener, the account it reads as, and what a test tells the answers apart by.
// A package that sees node embeds it beside the node it reads.
type Replay struct {
	Client  *wire.Client
	Account controller.Account
	Extra   []wire.Header // sent with every request, after the account's
	Profile profile.Profile
	Marks   profile.Fingerprint // what tells the controller that answered, by its head
}

// ReplayAt is a client of the Redfish listener at addr that reads as ReplayAccount.
func ReplayAt(t *testing.T, addr string) Replay {
	t.Helper()
	return Replay{Client: WireClient(t, addr), Account: ReplayAccount}
}

// Replayed is a Replay, or what embeds one.
type Replayed interface{ replay() *Replay }

func (r *Replay) replay() *Replay { return r }

// Credentials are the Basic credentials of r's account, or none when it has none.
func (r *Replay) Credentials() []wire.Header {
	if r.Account.UserName == "" {
		return nil
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(r.Account.UserName+":"+r.Account.Password))
	return []wire.Header{{Name: "Authorization", Value: basic}}
}

// Request is method on target as r's account sends it: its credentials, then the headers hs, then body as JSON when
// one is given.
func (r *Replay) Request(method, target string, hs []wire.Header, body ...string) *wire.Request {
	// The node closes a connection after an answer to an upload that it did not read whole, and does not announce it: the next
	// request may go out just before.
	req := &wire.Request{Method: method, Target: target, Resend: true,
		Headers: slices.Concat([]wire.Header{{Name: "Host", Value: "bmc"}}, r.Credentials(), hs)}
	if len(body) > 0 {
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/json"},
			wire.Header{Name: "Content-Length", Value: fmt.Sprint(len(body[0]))})
		req.Body = []byte(body[0])
	}
	return req
}

// Send is the answer to req as it came off the wire.
func (r *Replay) Send(t *testing.T, req *wire.Request) *wire.Response {
	t.Helper()
	var got []byte
	resp, _, err := r.Client.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
		var err error
		got, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		t.Fatalf("%s %.80s: %v", req.Method, req.Target, err)
	}
	resp.Body = got
	return resp
}

// Fetch sends method on path as r's account, with r's extra headers and body when one is given.
func (r *Replay) Fetch(t *testing.T, method, path string, body ...string) *wire.Response {
	t.Helper()
	return r.Send(t, r.Request(method, path, r.Extra, body...))
}

// StatusOf is the status r's node answers method on path with, sent as Fetch sends it: 0 for none, so that a
// goroutine that may outlive its test can call it.
func (r *Replay) StatusOf(method, path string) int {
	return statusFrom(r.Client, r.Request(method, path, r.Extra))
}

// Later sends method on path with body, on a connection of its own, and gives the status it was answered: 0 for none.
func (r *Replay) Later(t *testing.T, method, path string, body ...string) <-chan int {
	t.Helper()
	c, req := WireClient(t, r.Client.Addr), r.Request(method, path, r.Extra, body...)
	got := make(chan int, 1)
	go func() { got <- statusFrom(c, req) }()
	return got
}

// statusFrom is the status c is answered req with, 0 for none.
func statusFrom(c *wire.Client, req *wire.Request) int {
	resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
		_, err := io.Copy(io.Discard, b)
		return err
	})
	if err != nil {
		return 0
	}
	return resp.Status
}

// ServedLiteral is the literal at pointer in the body r serves at path, which must answer 200.
func ServedLiteral(t *testing.T, r Replayed, path, pointer string) string {
	t.Helper()
	got := r.replay().Fetch(t, "GET", path)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d %s", path, got.Status, got.Body)
	}
	at, err := jsondoc.Locate(got.Body, pointer)
	if err != nil {
		t.Fatalf("%s holds nothing at %s: %s", path, pointer, got.Body)
	}
	return string(got.Body[at.Start:at.End])
}

// ImageOf is the version the levels machine's image resource shows.
func ImageOf(t *testing.T, r Replayed) string {
	t.Helper()
	got := r.replay().Fetch(t, "GET", admitted.LevelsImage)
	var body struct{ Version string }
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %q, want the image", admitted.LevelsImage, got.Status, got.Body)
	}
	return body.Version
}

// RelayedAs is the id of the controller r's profile relays.
func RelayedAs(r Replayed) answerer.ID { return answerer.ID(RelayedBy(r.replay().Profile)) }

// RelayDated fails unless the answer's Date is the relay's, on a node whose clock stands at Epoch.
func RelayDated(t *testing.T, r Replayed, what string, got *wire.Response) {
	t.Helper()
	skew := RelayOf(r.replay().Profile).Skew.V
	if d := Date(t, got); !d.Equal(Epoch.Add(-skew)) {
		t.Errorf("%s: Date %v, want the relay's, %v behind %v", what, d, skew, Epoch)
	}
}

// ExpandsAs fails unless the answer to target is 200 with want, a derived body, in the head of c: the relay's Date
// with it when c is the relayed controller.
func ExpandsAs(t *testing.T, r Replayed, target string, want []byte, c answerer.ID) {
	t.Helper()
	got := r.replay().Fetch(t, "GET", target)
	if got.Status != 200 || !bytes.Equal(got.Body, want) {
		t.Errorf("GET %s = %d %.300q;\nwant 200 %.300q", target, got.Status, got.Body, want)
	}
	AnsweredBy(t, r.replay().Marks, "GET "+target, got, c)
	Derived(t, "GET "+target, got)
	if c == RelayedAs(r) {
		RelayDated(t, r, "GET "+target, got)
	}
}

// Validated is a node as its run validity tells of it.
type Validated interface{ Validity() operator.Validity }

// Divergences is how many expands n has refused at its own bounds, as run validity lists them.
func Divergences(n Validated) int {
	c := 0
	for _, d := range n.Validity().Divergences {
		if d.Kind == operator.ExpandBounds {
			c += d.Count
		}
	}
	return c
}

// CapturedDefects are the defects of the capture n serves, by the row of run validity that names each.
func CapturedDefects(n Validated) (rows []string) {
	for _, s := range n.Validity().Source {
		if s.Name == "captured defect" {
			rows = append(rows, s.Controller+": "+s.Value.(string)+" from "+s.From)
		}
	}
	return rows
}

// BootOf is how long m's controller c boots, as its platform states it or by default.
func BootOf(t *testing.T, m *machines.M, c answerer.ID) time.Duration {
	t.Helper()
	return generate.BootTime(&m.PlatformAt(t, m.Bundles(t)[0]).Hardware, string(c))
}

// SensorOf is the path of the first sensor of m's BMC, and the signal that its platform has drive its reading.
func SensorOf(t *testing.T, m *machines.M) (path, signal string) {
	t.Helper()
	path = m.Path("Sensor", 0)
	bodies := []quantity.Resource{{Path: path, Body: []byte(`{"Reading":1}`), Controller: string(answerer.BMC)}}
	for _, set := range m.PlatformAt(t, m.Bundles(t)[0]).Sets {
		for _, row := range set.Stated {
			bound, _ := quantity.Expand(bodies, []platform.StatedRow{row}) // refused for a row of any other place
			if k, ok := bound[path+"#/Reading"].Source.Key(); ok && k.Class() == statekey.QuantityKey {
				return path, k.Name()
			}
		}
	}
	t.Fatalf("the platform states no signal for the reading of %s", path)
	return "", ""
}

// FeedBody is the operator's body naming m's one external feed.
func FeedBody(t *testing.T, m *machines.M) string {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	return fmt.Sprintf(`{"feed":%q}`, OnlyKey(t, "power sources", pl.Hardware.Power.Sources))
}

// The query tests serve the test roost's relay machine, which holds what they ask of: accelerators of three links each
// behind the relay, a processor, sensors, a log and accounts behind the BMC.

// QryDump is the machine's records, written to a new file.
func QryDump(t *testing.T) string {
	t.Helper()
	return machines.Named(t, "relay").Crawl(t, fixtures.CrawlDir)
}

// QryImport imports the capture at path as the machine's family.
func QryImport(t *testing.T, path string) *importer.Store {
	t.Helper()
	m := machines.Named(t, "relay")
	return ImportedAs(t, path, m.Machine.Family, m.Families(t))
}

// QryRaw is the machine's records, which holds no query, imported as its family.
func QryRaw(t *testing.T) *importer.Store {
	t.Helper()
	return QryImport(t, QryDump(t))
}

// QryEdited is the machine's records as edit leaves them, imported as its family.
func QryEdited(t *testing.T, edit func([]answerer.Record) []answerer.Record) *importer.Store {
	t.Helper()
	return QryImport(t, Redumped(t, QryDump(t), edit))
}

// QryFanned is the machine's records with the system linking target n times, a pad of pad bytes beside, and target's
// body padded to its own size.
func QryFanned(t *testing.T, target string, n, pad, size int) *importer.Store {
	t.Helper()
	return QryEdited(t, func(recs []answerer.Record) []answerer.Record {
		return Fanned(t, recs, machines.QrySystem, target, n, pad, size)
	})
}

// QryProbedDir is the machine's capture directory with the probes the second pass sends, written to a new directory.
func QryProbedDir(t *testing.T) string {
	t.Helper()
	tree := machines.Named(t, "relay").Tree(t)
	return fixtures.SanitizedTree(t, fixtures.CaptureDirPasses, tree, fixtures.Tree{Seed: 7, Now: Crawled}).Dir
}

// QryProbed is the machine's capture with the probes, imported.
func QryProbed(t *testing.T) *importer.Store {
	t.Helper()
	return QryImport(t, QryProbedDir(t))
}

// QryQueries is the machine's family with every profile's queries set to bmc and its relay's to relay.
func QryQueries(t *testing.T, bmc, relay profile.Queries) profile.Table {
	t.Helper()
	return QueriedTable(machines.Named(t, "relay").Families(t), bmc, relay)
}
