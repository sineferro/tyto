// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
)

// Events is the event service that sends what the logs append: its subscriptions and its server-sent event stream, ""
// for none; a push that fails is tried again Retries times, Interval of node time apart.
type Events struct {
	Subscriptions, Stream string
	Retries               int
	Interval              time.Duration
	platform.EventService
}

// userAgent is what a push names its client: no product's, since the BMC a capture comes from is not known by it.
const userAgent = "Redfish-Event-Service"

// The bounds on what the event service holds and reads: the events waiting for one destination or one stream, after
// which a destination misses the next and a stream ends, the bytes of a subscription's body and of its destination and
// context, and the bytes of a destination's answer it reads.
const (
	maxQueued      = 128
	maxSubscribe   = 4 << 10
	maxDestination = 1 << 10
	maxContext     = 256
	maxHead        = 32 << 10 // of a destination's answer
	maxPushAnswer  = 4 << 10
)

// pushWall is the longest a push may take on wall time, from its dial to the end of its answer: a socket guard, and no
// logic, for a node clock that stands still while a destination never answers. It is the longest timeout a service
// may state.
const pushWall = 5 * time.Minute

// sender is a controller's event service: its subscriptions, each pushed to by a worker of its own so that none waits on
// another, and its streams. It is guarded by its logbook's mutex.
type sender struct {
	svc      *Events
	clk      clock.Clock
	guard    func(f func()) // runs each worker
	shell    []byte         // the subscription collection as captured
	listed   [][]byte       // its members as captured
	captured [][]byte       // those of them the controller still holds, which it lists, serves as captured and never pushes to
	renewed  func() bool    // the controller is another than the one captured
	gone     []string       // the paths of those captured, at any level, that a client deleted or whose id one of its own took
	client   *http.Client
	ctx      context.Context // what ends the workers; nil until the controller follows its machine
	subs     []*subscription
	nextSub  int
	streams  []*stream
	nextID   int // the id of the next event sent
}

// subscription is one destination subscribed, and the events waiting for it: pending, the one a worker ended with
// before its destination took it, first.
type subscription struct {
	id               int
	destination, ctx string
	queue            chan []byte
	pending          []byte
	w                *worker // nil while no worker pushes to it
}

// worker is the goroutine that pushes to one subscription: stop ends it, and done is closed once it has.
type worker struct {
	stop context.CancelFunc
	done chan struct{}
}

// stream is one client of the server-sent event stream.
type stream struct {
	feed   chan []byte
	closed bool
}

func newSender(s *Sim, e *Events) *sender {
	snd := &sender{svc: e, clk: s.clk, guard: s.guard, nextSub: 1, nextID: 1, renewed: func() bool {
		return s.part != "" && !s.first()
	}}
	if res, ok := s.src.Captured(e.Subscriptions); ok && res.Status/100 == 2 && wholeObject(res.Body) {
		snd.shell, snd.listed = withoutMember(res.Body, linkName), memberItems(res.Body)
		snd.captured = snd.made()
		snd.nextSub = highestID(snd.listed, nil) + 1
	}
	snd.client = pushClient()
	return snd
}

// pushClient is the client a push is sent with: no proxy, no connection kept, no redirect followed, and no push longer
// than pushWall.
func pushClient() *http.Client {
	return &http.Client{
		Timeout: pushWall,
		Transport: &http.Transport{
			TLSClientConfig:        &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // a BMC does not check the certificate
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: maxHead,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// start has the workers push, until ctx ends, from when the controller is up. It requires the logbook's mutex held.
func (snd *sender) start(ctx context.Context, up bool) {
	snd.ctx = ctx
	if up {
		snd.resume()
	}
}

// resume has a worker push to each subscription. It requires the logbook's mutex held.
func (snd *sender) resume() {
	for _, sub := range snd.subs {
		snd.run(sub)
	}
}

// run starts sub's worker, where the controller follows its machine and none runs. It requires the logbook's mutex held.
func (snd *sender) run(sub *subscription) {
	if snd.ctx == nil || sub.w != nil {
		return
	}
	ctx, stop := context.WithCancel(snd.ctx)
	sub.w = &worker{stop: stop, done: make(chan struct{})}
	done := sub.w.done
	go snd.guard(func() { snd.push(ctx, sub, done) })
}

// idle ends sub's worker and waits for it, so that what it held is sub's again.
func (sub *subscription) idle() {
	if sub.w != nil {
		sub.w.stop()
		<-sub.w.done
		sub.w = nil
	}
}

// halt ends every push, dropping what waits for it, and every stream, as the controller going down does. It requires
// the logbook's mutex held.
func (snd *sender) halt() {
	for _, sub := range snd.subs {
		sub.idle()
		sub.pending = nil
		for len(sub.queue) > 0 {
			<-sub.queue
		}
	}
	for _, st := range slices.Clone(snd.streams) {
		snd.end(st)
	}
}

// dropped ends every subscription and stream, and has the controller hold the subscriptions captured again, as a
// restore and a factory default do. It requires the logbook's mutex held.
func (snd *sender) dropped() {
	snd.halt()
	snd.subs, snd.captured, snd.gone = nil, snd.made(), nil
}

// made is the subscriptions captured, of which a controller put in the place of the one captured has none.
func (snd *sender) made() [][]byte {
	if snd.renewed != nil && snd.renewed() {
		return nil
	}
	return slices.Clone(snd.listed)
}

// event is the Event that tells of a, appended to g, as id, with the subscription's context where it gives one. Its origin is
// the entry where the model names no other.
func (snd *sender) event(g *grown, a AppendedEntry, id int, with string) []byte {
	m := g.modelOf(a)
	type record struct {
		EventType         string            `json:"EventType"`
		EventID           string            `json:"EventId"`
		EventTimestamp    string            `json:"EventTimestamp"`
		Severity          string            `json:"Severity"`
		Message           string            `json:"Message"`
		MessageID         string            `json:"MessageId,omitempty"`
		MessageArgs       []string          `json:"MessageArgs,omitempty"`
		OriginOfCondition map[string]string `json:"OriginOfCondition"`
	}
	b, _ := jsonv2.Marshal(struct {
		ODataType string   `json:"@odata.type"`
		ID        string   `json:"Id"`
		Name      string   `json:"Name"`
		Context   string   `json:"Context,omitempty"`
		Events    []record `json:"Events"`
	}{"#Event.v1_7_0.Event", strconv.Itoa(id), "Event Array", with, []record{{"Alert", strconv.Itoa(id),
		g.date(a.At), m.Severity, m.Message, m.MessageID, m.MessageArgs,
		map[string]string{"@odata.id": cmp.Or(m.Origin, g.entryPath(a.ID))}}}})
	return b
}

// send queues the event of a, appended to g, for each subscription and each stream. A subscription whose queue is full
// misses it; a stream whose client has not read what it was sent ends. It requires the logbook's mutex held.
func (snd *sender) send(g *grown, a AppendedEntry) {
	id := snd.nextID
	snd.nextID++
	for _, sub := range snd.subs {
		select {
		case sub.queue <- snd.event(g, a, id, sub.ctx):
		default:
		}
	}
	line := []byte("id: " + strconv.Itoa(id) + "\ndata: " + string(snd.event(g, a, id, "")) + "\n\n")
	for _, st := range slices.Clone(snd.streams) {
		select {
		case st.feed <- line:
		default:
			snd.end(st)
		}
	}
}

// push sends sub its events, one at a time, each tried again as the service states until a destination takes it,
// until ctx ends, and then closes done; an event it has not seen taken is sub's pending one. Tries start Interval apart,
// so that one the destination never answers is tried again once it times out, or once the interval has passed where it
// is the longer.
func (snd *sender) push(ctx context.Context, sub *subscription, done chan struct{}) {
	defer close(done)
	ev := sub.pending
	sub.pending = nil
	for {
		if ev == nil {
			select {
			case <-ctx.Done():
				return
			case ev = <-sub.queue:
			}
		}
		for try := 0; ; try++ {
			next := snd.clk.NewTimer(snd.svc.Interval)
			took := snd.post(ctx, sub.destination, ev)
			// An event the destination took is done, though the push ended as it was answered: sent again, it would come twice.
			if took || try == snd.svc.Retries && ctx.Err() == nil {
				next.Stop()
				break
			}
			select {
			case <-ctx.Done():
			case <-next.C():
			}
			next.Stop()
			if ctx.Err() != nil {
				sub.pending = ev
				return
			}
		}
		ev = nil
	}
}

// post sends ev to destination, and says whether it took it: a 2xx answer within the timeout of node time. What the
// destination answers is read no further than a bound, and never kept.
func (snd *sender) post(ctx context.Context, destination string, ev []byte) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var late atomic.Bool
	t := snd.clk.AfterFunc(snd.svc.Timeout, func() {
		late.Store(true)
		cancel()
	})
	defer t.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, destination, bytes.NewReader(ev))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := snd.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPushAnswer))
	posted(ctx, destination, resp.StatusCode/100 == 2)
	// Only the timeout refuses a 2xx: one read as the push ends was still taken, and sent again it would come twice.
	return resp.StatusCode/100 == 2 && !late.Load()
}

// textsOf are the texts that body gives the properties named, by name, or the verdict that refuses it: Malformed for one that
// is no object, or of more than most bytes, and TypeError for a property, prop, that is no text.
func textsOf(body []byte, most int, names ...string) (got map[string]string, v Verdict, prop string) {
	var b map[string]jsontext.Value
	if len(body) > most || !wholeObject(body) || jsonv2.Unmarshal(body, &b) != nil {
		return nil, Malformed, ""
	}
	got = map[string]string{}
	for _, name := range names {
		raw, ok := b[name]
		if !ok {
			continue
		}
		var text string
		if raw.Kind() != '"' || jsonv2.Unmarshal(raw, &text) != nil {
			return nil, TypeError, name
		}
		got[name] = text
	}
	return got, Passed, ""
}

// subscribed is the destination and context a subscription's body names, or the verdict that refuses it and the
// property it refuses: a body that is no object, or past its bound, is malformed; one with no destination misses it;
// one of the three not a string is of the wrong type; a destination that is not an http or https URL with a host and no
// credentials, or longer than its bound, or a context longer than its, is not in the format; and a protocol but
// Redfish is not in the list. Any other property is the client's own, which a subscription does not hold.
func subscribed(body []byte) (destination, ctx string, v Verdict, prop string) {
	got, v, prop := textsOf(body, maxSubscribe, "Destination", "Protocol", "Context")
	if v != Passed {
		return "", "", v, prop
	}
	dest, ok := got["Destination"]
	switch p, named := got["Protocol"]; {
	case !ok:
		return "", "", Unjudged, "Destination"
	case named && p != "Redfish":
		return "", "", NotInList, "Protocol"
	case len(got["Context"]) > maxContext:
		return "", "", FormatError, "Context"
	}
	u, err := url.Parse(dest)
	if err != nil || len(dest) > maxDestination || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.Fragment != "" {
		return "", "", FormatError, "Destination"
	}
	return dest, got["Context"], Passed, ""
}

// subscriptions answers a write of the subscription collection or one of its members: a POST of the collection
// subscribes, past the bound refused in the family's limit form, and a DELETE of a member unsubscribes. It reports false
// for any other path.
func (s *Sim) subscriptions(r *Request, now time.Time) (Answer, bool) {
	b := s.book
	if b == nil || b.sent == nil {
		return Answer{}, false
	}
	snd, f := b.sent, s.writeRules.Forms
	coll := strings.TrimSuffix(r.Path, "/") == snd.svc.Subscriptions
	id, member := snd.member(r.Path)
	switch {
	case coll && r.Method == http.MethodPost:
	case member && r.Method == http.MethodDelete:
		b.mu.Lock()
		defer b.mu.Unlock()
		b.sync()
		i := slices.IndexFunc(snd.subs, func(sub *subscription) bool { return strconv.Itoa(sub.id) == id })
		c := capturedAt(snd.captured, r.Path)
		switch {
		case i >= 0:
			snd.subs[i].idle()
			snd.subs = slices.Delete(snd.subs, i, i+1)
		case c >= 0:
			snd.gone = append(snd.gone, memberID(snd.captured[c]))
			snd.captured = slices.Delete(snd.captured, c, c+1)
		default:
			return s.missing(r.Path, now), true
		}
		return s.reply(f.Done.V, now, ""), true
	case coll || member:
		a := s.notAllowed(r.Method, Resource{})
		a.Header = s.dated(a.Header, now)
		return a, true
	default:
		return Answer{}, false
	}
	dest, ctx, v, prop := subscribed(r.Body)
	switch {
	case v == Unjudged:
		return s.reply(f.Missing.V, now, prop, prop), true
	case v != Passed:
		return s.reply(*s.verdict(v), now, prop, "", prop), true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	if len(snd.subs) >= snd.svc.EventService.Subscriptions {
		return s.reply(f.Limit.V, now, ""), true
	}
	sub := &subscription{id: snd.nextSub, destination: dest, ctx: ctx, queue: make(chan []byte, maxQueued)}
	snd.nextSub++
	snd.subs = append(snd.subs, sub)
	if !b.down() {
		snd.run(sub)
	}
	path := snd.svc.Subscriptions + "/" + strconv.Itoa(sub.id)
	h := append(s.dated(typed(s.src.Head(), profile.Redfish), now), wire.Header{Name: "Location", Value: path})
	return Answer{Status: http.StatusCreated, Header: h, Body: snd.destination(sub)}, true
}

// member is the id of the subscription p names, in either slash form.
func (snd *sender) member(p string) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimSuffix(p, "/"), snd.svc.Subscriptions+"/")
	return id, ok && id != "" && !strings.Contains(id, "/")
}

// capturedAt is the index in captured of the subscription captured at p, -1 for none.
func capturedAt(captured [][]byte, p string) int {
	p = strings.TrimSuffix(p, "/")
	return slices.IndexFunc(captured, func(it []byte) bool { return memberID(it) == p })
}

// destination is sub as a client reads it.
func (snd *sender) destination(sub *subscription) []byte {
	b, _ := jsonv2.Marshal(struct {
		ODataID     string `json:"@odata.id"`
		ODataType   string `json:"@odata.type"`
		ID          string `json:"Id"`
		Name        string `json:"Name"`
		Destination string `json:"Destination"`
		Context     string `json:"Context"`
		Protocol    string `json:"Protocol"`
	}{snd.svc.Subscriptions + "/" + strconv.Itoa(sub.id), "#EventDestination.v1_14_0.EventDestination",
		strconv.Itoa(sub.id), "Event Subscription " + strconv.Itoa(sub.id), sub.destination, sub.ctx, "Redfish"})
	return b
}

// eventRead is the answer to a GET of the subscription collection, a subscription, or the stream, as of view; false for
// any other path, and for a subscription or a collection that is as captured. The stream answers, past its bound, in the
// family's general error, 503.
func (s *Sim) eventRead(r *Request, view View) (Answer, bool) {
	b := s.book
	if b == nil || b.sent == nil || r.Method != http.MethodGet {
		return Answer{}, false
	}
	now := view.Machine.Now()
	switch res, held, mine := s.subscribedAt(r.Path, view); {
	case mine && held:
		return Answer{Status: res.Status, Header: s.dated(res.Header, now), Body: res.Body}, true
	case mine:
		return s.missing(r.Path, now), true
	}
	snd := b.sent
	if snd.svc.Stream == "" || strings.TrimSuffix(r.Path, "/") != snd.svc.Stream {
		return Answer{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	if len(snd.streams) >= snd.svc.Streams {
		return Answer{Status: http.StatusServiceUnavailable, Header: s.dated(s.errorHead(), now),
			Body: errorBody(s.errs, "GeneralError")}, true
	}
	st := &stream{feed: make(chan []byte, maxQueued)}
	snd.streams = append(snd.streams, st)
	h := s.dated([]wire.Header{{Name: "Content-Type", Value: "text/event-stream"}, {Name: "Cache-Control", Value: "no-cache"}},
		now)
	return Answer{Status: http.StatusOK, Header: h, Feed: st.feed, Done: func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		snd.end(st)
	}}, true
}

// subscribedAt is the subscription collection or the subscription at path, in either slash form, as of view, and whether there
// is one there; mine is false for any other path, and where the capture answers: a collection that is as captured, and a
// subscription captured that the controller still holds.
func (s *Sim) subscribedAt(path string, view View) (res Resource, held, mine bool) {
	b := s.book
	if b == nil || b.sent == nil {
		return Resource{}, false, false
	}
	snd, p := b.sent, strings.TrimSuffix(path, "/")
	id, member := snd.member(path)
	collection := p == snd.svc.Subscriptions && snd.shell != nil
	if !collection && !member {
		return Resource{}, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sync()
	subs, captured := snd.subs, snd.captured
	if m := s.remembered(view); m != nil {
		subs, captured = m.subs, m.captured
	}
	if collection {
		if len(subs) == 0 && len(captured) == len(snd.listed) {
			return Resource{}, false, false
		}
		items := slices.Clone(captured)
		for _, sub := range subs {
			items = append(items, ref(snd.svc.Subscriptions+"/"+strconv.Itoa(sub.id)))
		}
		c, _ := s.src.Captured(snd.svc.Subscriptions)
		return s.tagged(p, Resource{Status: http.StatusOK, Header: c.Header, Body: c.Body}, c.Body,
			withMembers(snd.shell, items), view), true, true
	}
	for _, sub := range subs {
		if strconv.Itoa(sub.id) == id {
			return Resource{Status: http.StatusOK, Header: typed(s.src.Head(), profile.Redfish), Body: snd.destination(sub)},
				true, true
		}
	}
	return Resource{}, false, capturedAt(captured, p) < 0
}

// end ends st, once. It requires the logbook's mutex held.
func (snd *sender) end(st *stream) {
	if !st.closed {
		st.closed = true
		close(st.feed)
	}
	snd.streams = slices.DeleteFunc(snd.streams, func(o *stream) bool { return o == st })
}

// without drops each subscription captured at a path of gone, or whose id one of subs has: a client's own is the one the
// controller holds at its path, and the captured one stays gone once it is deleted.
func (snd *sender) without(gone []string) {
	snd.gone = slices.Clone(gone)
	snd.captured = slices.DeleteFunc(snd.captured, func(it []byte) bool {
		at := memberID(it)
		id, _ := snd.member(at)
		if slices.ContainsFunc(snd.subs, func(sub *subscription) bool { return strconv.Itoa(sub.id) == id }) {
			snd.gone = append(snd.gone, at)
		}
		return slices.Contains(snd.gone, at)
	})
}

// carried takes from's subscriptions, with what waits for each, which captured ones are gone, the ids it gives next,
// and its boot, in place of its own: they are the controller's, which a move to another level keeps. The subscriptions
// captured are its own level's, less those gone. The workers run once the controller follows its machine and is up.
func (b *logbook) carried(from *logbook) {
	if b == nil || from == nil {
		return
	}
	from.mu.Lock()
	booting, until := from.booting, from.until
	var kept *sender
	if snd := from.sent; snd != nil {
		for _, sub := range snd.subs {
			sub.idle()
		}
		kept = &sender{subs: snd.subs, gone: snd.gone, nextSub: snd.nextSub, nextID: snd.nextID}
		snd.subs = nil
	}
	from.mu.Unlock()
	b.mu.Lock()
	b.booting, b.until = booting, until
	if b.sent != nil && kept != nil {
		b.sent.subs, b.sent.nextSub, b.sent.nextID = kept.subs, max(kept.nextSub, b.sent.nextSub), kept.nextID
		b.sent.without(kept.gone)
	}
	b.mu.Unlock()
	if booting {
		b.wakeAt(until)
	}
}
