// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/internal/wire"
)

// maxRuns is the most runs a capture may have: the first and 100 resumes.
const maxRuns = 101

// unresumable are the stops that end a capture for good, but for a resume's pin.
var unresumable = []capdir.Stop{capdir.StopComplete, capdir.StopAuth, capdir.StopPolicy, capdir.StopMaxLog,
	capdir.StopMaxBodies, capdir.StopMaxLine, capdir.StopPin}

// ends says whether stop, the stop of the capture's nth run, ends it for good: a resume's pin stop does
// not, so the new leaf can be named on the next resume.
func ends(stop capdir.Stop, nth int) bool {
	return slices.Contains(unresumable, stop) && (stop != capdir.StopPin || nth == 1)
}

// identifies says whether v names the code it was built from: a dirty tree, in the stamp's form or Go's
// module form, or an unknown one does not, and the crawl's decisions are that code's.
func identifies(v string) bool {
	return v != "unknown" && !strings.HasSuffix(v, "-dirty") && !strings.HasSuffix(v, "+dirty")
}

const errAnotherBuild = "the capture was made by another build: resume it with that build, or capture again"

// opened is the capture a resume goes on with: the journal its settings came from, and the directory as
// Do reads it under the lock.
type opened struct {
	j  journal.Journal
	re *capdir.Resumed
}

// Resume is the run that goes on with the capture directory at dir: every setting its first run's, as
// its journal records them. Do takes the directory's lock and reads it, refusing a journal that changed
// since. The caller names the target, which must be the recorded one, gives the credentials, the clock and
// the network, and may raise the request and runtime caps and name the leaf to pin.
func Resume(dir string) (*Run, error) {
	const unresumable = "--resume names no capture that can be resumed: its %s cannot be read"
	if capdir.Unbegun(dir) {
		return nil, exit.Usagef("--resume names a directory whose run was stopped before it sent anything: it holds nothing " +
			"to resume, so capture again; it can be removed")
	}
	line, err := capdir.ReadMarker(dir)
	if err != nil {
		return nil, exit.Usagef(unresumable, "marker")
	}
	if tool, ver, err := marker.Of(line); err != nil || tool != marker.Capture || ver != version.String() {
		return nil, exit.Usagef("%s", errAnotherBuild)
	}
	j, err := journal.Read(dir)
	if err != nil {
		return nil, exit.Usagef(unresumable, "journal")
	}
	r, err := journaled(j.Settings)
	if err != nil {
		return nil, err
	}
	r.Out = Dir{Path: dir}
	r.resume = &opened{j: j}
	return r, nil
}

// checked makes every check a resume makes before it sends anything, under the lock, and lets the lock go:
// a capture that cannot be resumed is refused before credentials are asked for. Do checks it all again.
func (r *Run) checked() error {
	if err := r.anchored(); err != nil {
		return err
	}
	s := r.started()
	err := s.reopen()
	if s.lockF != nil {
		err = errors.Join(err, s.lockF.Close())
	}
	return err
}

// locked takes the lock on the capture a resume goes on with and reads it, refusing a journal other than
// the one the run's settings came from.
func (s *state) locked() error {
	dir := s.r.Out.Path
	f, err := dirlock.Lock(s.r.Clock, dir, true)
	if err != nil {
		return exit.Usagef("the capture is locked by another run, or cannot be opened")
	}
	s.lockF = f
	if j, err := journal.Read(dir); err != nil || !reflect.DeepEqual(j, s.r.resume.j) {
		return exit.Usagef("the capture's journal changed since the resume read it")
	}
	if s.r.resume.re, err = capdir.Check(dir, s.r.resume.j.Seq+1, s.r.Limits.MaxBody); err != nil {
		return exit.Usagef("the capture's lines and bodies cannot be read back as written")
	}
	return nil
}

// anchored refuses a resume whose target is not the one its capture records.
func (r *Run) anchored() error {
	if r.Target == nil || r.Target.String() != r.resume.j.Settings["target"] {
		return exit.Usagef("--target with --resume must be the capture's own target")
	}
	return nil
}

// begun starts a first run: the lock, the directory and its first journal.
func (s *state) begun() error {
	f, err := dirlock.Lock(s.r.Clock, s.r.Out.Path, true)
	if err != nil {
		return err
	}
	s.lockF = f
	if err := capdir.Clear(s.r.Out.Path); err != nil {
		return err
	}
	if s.w, err = capdir.Create(s.r.Out.Path, marker.Capture, s.c); err != nil {
		return err
	}
	s.w.LimitBodies(maxBodies)
	s.j = journal.Journal{Settings: s.r.journalKeys(), Sessions: []string{}, Probes: []journal.SentProbe{},
		Runs: []capdir.Run{{Start: s.start.UTC()}}}
	s.pin = s.r.Pin
	if err := journal.Write(s.r.Out.Path, s.journal()); err != nil {
		return err
	}
	killHook("journal", 0)
	return nil
}

// reopen takes up the capture a resume goes on with, refusing one that cannot be resumed, and rebuilds
// the run it goes on from. It changes nothing in the directory: takeUp does, once the live root agrees.
func (s *state) reopen() error {
	if err := s.locked(); err != nil {
		return err
	}
	j, re := s.r.resume.j, s.r.resume.re
	c := re.Capture
	switch {
	case ends(j.Stop, len(j.Runs)) || ends(c.Stop, max(1, len(c.Runs))):
		return exit.Usagef("the capture has ended, and cannot be resumed")
	case len(j.Runs) >= maxRuns:
		return exit.Usagef("the capture has been resumed %d times", maxRuns-1)
	case !builtHere(c.Tool):
		return exit.Usagef("%s", errAnotherBuild)
	case !identifies(version.String()):
		return exit.Usagef("this build's version does not identify its code, so it resumes no capture")
	}
	last := len(re.Requests)
	if last != j.Seq && last != j.Seq+1 {
		return exit.Usagef("the journal is out of step with the lines")
	}
	inForce, err := journaled(j.Settings)
	if err != nil {
		return exit.Usagef("the journal's settings cannot be read")
	}
	for _, rw := range settings {
		if rw.resume == resumeRaised && rw.lower(s.r, inForce) {
			return exit.Usagef("a cap with --resume is no lower than the one in force")
		}
	}
	lim := s.r.Limits
	s.w, s.j = re.Writer, j
	s.w.LimitBodies(maxBodies)
	// The run changes its own journal, never the one it was resumed from, which Do reads again to compare.
	s.j.Runs, s.j.Probes = slices.Clone(j.Runs), slices.Clone(j.Probes)
	s.c.Start = c.Start
	s.seq, s.lastLine, s.sent = last, j.Seq, j.Requests
	s.carried = time.Duration(j.RuntimeMS) * time.Millisecond
	s.unhealthy = time.Duration(j.UnhealthyMS) * time.Millisecond
	s.fails, s.errRun, s.c.Guards, s.c.Skew = j.Backoff, j.ErrorRun, j.Guards, j.Skew
	s.undeleted, s.dropped = slices.Clone(j.Sessions), j.SessionsDropped
	if j.ScrubSalt != "" {
		s.salt, _ = hex.DecodeString(j.ScrubSalt) // the reader checked it
		s.key = credential.NewKey(s.r.Auth.Password, s.salt)
	}
	// Recalled before anything is written, so the earlier runs' secrets are scrubbed wherever the resume meets them.
	s.issued, s.issuedOut, s.hidden = slices.Clone(j.Secrets), j.SecretsDropped, slices.Clone(j.HiddenSessions)
	for _, ds := range append(slices.Clone(j.Secrets), j.HiddenSessions) {
		s.scrub.Recall(s.key, digestsOf(ds))
	}
	if j.TLS != nil {
		s.tlsSeen, s.c.TLS = true, *j.TLS
	}
	s.pin = s.r.Pin
	if s.pin == nil && j.LeafSHA256 != "" {
		s.pin, _ = hex.DecodeString(j.LeafSHA256)
	}
	if last == j.Seq+1 {
		if err := s.advance(re.Requests); err != nil {
			return err
		}
	}
	switch {
	case s.sent >= lim.MaxRequests:
		return exit.Usagef("no request is left under --max-requests")
	case lim.MaxRuntime-s.carried <= 0:
		return exit.Usagef("no time is left under --max-runtime")
	}
	s.stale = slices.Clone(s.undeleted)
	if s.prior, err = s.byStep(re.Requests); err != nil {
		return err
	}
	for _, l := range re.Requests {
		if l.Method == "GET" && l.Status/100 == 2 && l.Error == "" && !loginless(l.URL) && l.Phase != capdir.PhaseProbe {
			s.witness = l.URL // as the run that read it had it
			break
		}
	}
	s.refusing = s.witness == "" && slices.ContainsFunc(re.Requests, func(l capdir.Request) bool {
		return l.Method == "GET" && l.Status == http.StatusUnauthorized
	})
	if err := s.rehearse(); err != nil {
		return err
	}
	prev := &s.j.Runs[len(s.j.Runs)-1]
	if prev.Stop == "" {
		prev.Stop = capdir.StopKilled
	}
	gap := s.start.Sub(j.Written)
	run := capdir.Run{Start: s.start.UTC(), StaleLogout: []string{}}
	if gap < 0 {
		run.ClockBack = true
	} else {
		run.GapMS = gap.Milliseconds()
	}
	s.j.Runs = append(s.j.Runs, run)
	s.j.Stop = ""
	return nil
}

// takeUp repairs what a kill left and writes the journal with this run in it, before the resume writes
// anything else, so a kill from then on finds the directory in step. It does so once; a first run has
// nothing to take up.
func (s *state) takeUp() error {
	if s.r.resume == nil || s.tookUp {
		return s.takeErr
	}
	s.tookUp = true
	if s.takeErr = s.r.resume.re.Repair(); s.takeErr == nil {
		s.takeErr = journal.Write(s.r.Out.Path, s.journal())
		killHook("journal", s.lastLine)
	}
	return s.takeErr
}

// anchor refuses a resume whose live root names another session collection than the one the capture
// recorded, before anything else is sent or written: the earlier runs' sessions are deleted in it.
func (s *state) anchor(root reply) {
	if s.prior == nil || s.prior.root == nil || root.resp == nil {
		return
	}
	live, _, errLive := rootLinks(root.resp.Body)
	recorded, _, errRecorded := rootLinks(s.prior.root.resp.Body)
	if errLive != nil || errRecorded != nil || live != recorded {
		s.refusal = exit.Usagef("the target's service root names another session collection than the capture's")
	}
}

// rooted reads the plan's root: the first run's root line when there is one, else root. A root past --max-body ends
// the run at the policy stop: a plan from part of it is no plan of the BMC.
func (s *state) rooted(root reply) *stop {
	root = s.planRoot(root)
	var err error
	if errors.Is(root.err, wire.ErrBodyOver) {
		return stopped(capdir.StopPolicy)
	}
	if s.collection, s.systems, err = rootLinks(root.resp.Body); err != nil {
		return stopped(capdir.StopPolicy)
	}
	etag, _ := wire.Get(root.resp.Headers, "ETag")
	s.named = rootNames(root.resp.Body, etag)
	return nil
}

// planRoot is the root the crawl starts at: the first run's root line when there is one, else root.
func (s *state) planRoot(root reply) reply {
	if s.prior != nil && s.prior.root != nil {
		return *s.prior.root
	}
	return root
}

// rehearse rebuilds the start of the run from the earlier runs' lines before anything is sent: the
// start snapshot and host state, once, and the crawl, refusing lines that do not replay as a run wrote
// them. A stop the rebuild meets under the first run's bounds is the resume's.
func (s *state) rehearse() error {
	p := s.prior
	if p.startSnap != nil {
		s.c.Sessions.Start = s.snapshotOf(*p.startSnap, p.sessions)
	}
	if p.members != nil {
		// Read back alone, these send nothing.
		ids, _ := s.members(context.Background(), p.members)
		if !slices.ContainsFunc(ids, func(id string) bool { return plainPath(id) && p.startHost[id] == nil }) {
			s.ids = ids
			s.c.HostState.Start, s.relays, _ = s.powerStates(context.Background(), ids, p.startHost)
		}
	}
	if p.root == nil || len(p.crawl) == 0 {
		return nil
	}
	if s.rebuilt = s.rooted(reply{}); s.rebuilt == nil {
		s.rebuilt = s.begin(reply{})
	}
	if s.rebuilt != nil {
		return nil
	}
	if s.c.HostState.Start == nil {
		return exit.Usagef("crawl lines with a system unread before them")
	}
	s.cr.picks.relays = s.relays
	st, err := s.replay(p.crawl, p.unanswered)
	if err != nil || st != nil && st.reason != capdir.StopMaxLinks {
		return exit.Usagef("the crawl lines do not replay as a run wrote them")
	}
	s.rebuilt = st
	return nil
}

// lastProbe is the place in probes of the last attempt at the probe id, or -1: a probe whose attempt
// never went out is sent again, its line the last attempt's.
func lastProbe(probes []journal.SentProbe, id capdir.ProbeID) int {
	for i := len(probes) - 1; i >= 0; i-- {
		if probes[i].ID == id {
			return i
		}
	}
	return -1
}

// loginPath is the session a login line made: the path its 2xx answer's Location names, if any.
func (s *state) loginPath(l *capdir.Request) string {
	if l.Method != "POST" || l.Status/100 != 2 {
		return ""
	}
	i := slices.IndexFunc(l.RespHeaders, func(h [2]string) bool { return strings.EqualFold(h[0], "Location") })
	if i < 0 {
		return ""
	}
	return s.sessionPath(l.RespHeaders[i][1])
}

// staleAt says whether line i of lines is a resume's DELETE of an earlier run's session: one of the
// DELETEs right after the login that right follows a run's root GET, of another session than the one that
// login's line records. A session taken from a head cut short has no line naming it, and is the run's own.
// The run decides it as it sends; the lines alone decide it the same way.
func (s *state) staleAt(lines []capdir.Request, i int) bool {
	if lines[i].Method != "DELETE" {
		return false
	}
	k := i - 1
	for k >= 0 && lines[k].Method == "DELETE" {
		k--
	}
	if k < 1 || lines[k].Method != "POST" {
		return false
	}
	root, own := lines[k-1], s.loginPath(&lines[k])
	return root.Phase == capdir.PhaseSession && root.Method == "GET" && root.URL == serviceRoot && own != "" &&
		lines[i].URL != own
}

// advance takes the last of lines, which a kill left the journal one behind, as the run would have, by the
// same path the run takes its own lines.
func (s *state) advance(lines []capdir.Request) error {
	l := &lines[len(lines)-1]
	rep, err := s.replyOf(l)
	if err != nil {
		return exit.Usagef("the line the journal lacks cannot be read back")
	}
	s.taken(l, s.staleAt(lines, len(lines)-1))
	s.lastLine = l.Seq
	ok := rep.resp != nil && rep.resp.Status/100 == 2
	switch {
	case l.Method == "POST":
		if p := s.loginPath(l); p != "" {
			s.took(p)
		}
	case l.Method == "DELETE", l.Phase == capdir.PhaseSession && l.URL == serviceRoot:
	case l.Phase == capdir.PhaseHealth && l.URL == serviceRoot:
		if !ok || failure(rep) {
			s.backoff()
			s.c.Guards.Backoff++
		}
	default:
		if failure(rep) || s.settle(rep) {
			s.backoff()
			s.c.Guards.Backoff++
		}
	}
	return nil
}

// taken is what a line written means for the run's count and the journal: the run's own line as it is
// written, and the line a kill left the journal behind as a resume reads it back.
func (s *state) taken(l *capdir.Request, stale bool) {
	if !stale {
		s.sent++
	}
	switch {
	case l.Phase == capdir.PhaseProbe:
		if n := len(s.j.Probes); n > 0 && s.j.Probes[n-1].Seq == 0 {
			s.j.Probes[n-1].Seq = l.Seq
		}
	case l.Phase == capdir.PhasePass2:
		s.j.Pass2 = true
	case l.Method == "DELETE" && (l.Status/100 == 2 || l.Status == http.StatusNotFound):
		s.undeleted = slices.DeleteFunc(s.undeleted, func(p string) bool { return p == l.URL })
	}
}

// took makes the session at path the run's current one among those not yet deleted.
func (s *state) took(path string) {
	if s.holding {
		s.tookHeld = path // no journal names it before its login's line
		return
	}
	s.undeleted = slices.Insert(slices.DeleteFunc(s.undeleted, func(p string) bool { return p == path }), 0, path)
}

// journal is the journal as the run stands.
func (s *state) journal() journal.Journal {
	j := s.j
	now := s.r.Clock.Now()
	j.Seq, j.Written, j.Requests = s.lastLine, now.UTC(), s.sent
	j.RuntimeMS = (s.carried + now.Sub(s.start)).Milliseconds()
	unhealthy := s.unhealthy
	if !s.sick.IsZero() {
		unhealthy += now.Sub(s.sick)
	}
	j.UnhealthyMS = max(unhealthy, 0).Milliseconds()
	j.Backoff, j.ErrorRun, j.Guards, j.Skew = s.fails, s.errRun, s.c.Guards, s.c.Skew
	j.ScrubSalt, j.Secrets, j.SecretsDropped = hex.EncodeToString(s.salt), slices.Clone(s.issued), s.issuedOut
	// A session whose path holds one of the run's secrets is not named, so no journal holds the secret, but kept by
	// its digest for a resume to find; unless the secret is the password, which the digest would check a guess at.
	j.Sessions, j.HiddenSessions = []string{}, slices.Clone(s.hidden)
	unnamed := 0
	for _, p := range s.undeleted[:min(journal.MaxSessions-len(s.hidden), len(s.undeleted))] {
		switch {
		case s.scrub.String(p) == p:
			j.Sessions = append(j.Sessions, p)
		case s.pw.String(p) == p && len(p) <= journal.MaxDigest:
			j.HiddenSessions = append(j.HiddenSessions, stored(s.key.Digest(p)))
		default:
			unnamed++
		}
	}
	var out, lost int
	j.Secrets, j.HiddenSessions, out, lost = fitted(j.Secrets, j.HiddenSessions)
	j.SecretsDropped += out
	j.SessionsDropped = s.droppedNow() + unnamed + lost
	j.Probes = slices.Clone(s.j.Probes)
	j.Runs = slices.Clone(s.j.Runs)
	if s.tlsSeen {
		j.TLS = new(s.scrubbedTLS(s.c.TLS))
		j.LeafSHA256 = s.c.TLS.LeafSHA256
	}
	if s.pin != nil {
		j.LeafSHA256 = hex.EncodeToString(s.pin)
	}
	return j
}

// droppedNow is how many sessions the journal cannot name, nor know by digest, whose DELETE has not come back ok or
// gone.
func (s *state) droppedNow() int {
	return s.dropped + max(0, len(s.undeleted)+len(s.hidden)-journal.MaxSessions)
}

// flush writes the journal once a line was written since it last was.
func (s *state) flush() {
	if s.pending && s.writeErr == nil {
		s.save("journal")
	}
}

// save writes the journal as the run stands, and is a point, named at, where a test may kill the run.
func (s *state) save(at string) {
	s.pending = false
	if journal.Write(s.r.Out.Path, s.journal()) != nil {
		s.writeFailed()
		return
	}
	killHook(at, s.lastLine)
}

// ended writes the journal as the run ends it, or removes it once the capture cannot be resumed.
func (s *state) ended(reason capdir.Stop) error {
	if ends(reason, len(s.j.Runs)) {
		return journal.Remove(s.r.Out.Path)
	}
	// A raise is the capture's once the run that made it ends, as capture.json records it.
	s.j.Settings = maps.Clone(s.j.Settings)
	for _, rw := range settings {
		if rw.resume == resumeRaised {
			s.j.Settings[rw.key] = rw.save(s.r)
		}
	}
	s.j.Stop = reason
	return journal.Write(s.r.Out.Path, s.journal())
}

// replyOf is the reply a line records, its body read back from its file and its error as the words the
// run wrote it in. A partial head is not in a line, so none is rebuilt.
func (s *state) replyOf(l *capdir.Request) (reply, error) {
	rep := reply{sent: true, answered: l.Status != 0 || l.Error == "", written: true, seq: l.Seq, file: l.Body,
		err: errorOf(l.Error, s.r.Limits.MaxBody)}
	if l.Status == 0 {
		return rep, nil
	}
	resp := &wire.Response{Status: l.Status, Reason: l.Reason}
	for _, h := range l.RespHeaders {
		resp.Headers = append(resp.Headers, wire.Header{Name: h[0], Value: h[1]})
	}
	if l.Body != nil {
		body, err := s.w.ReadBody(*l.Body)
		if err != nil {
			return reply{}, err
		}
		resp.Body = withoutBOM(body)
	}
	rep.resp = resp
	return rep, nil
}

// prior is what the lines of the runs before this one did, by the step of the run each belongs to. The
// replies of the steps before the crawl are read back once.
type prior struct {
	root      *reply
	startSnap *reply
	members   *reply
	startHost map[string]*reply
	crawl     []capdir.Request
	probes    map[int]*capdir.Request
	pass2     map[string]*capdir.Request
	endHost   map[string]*reply
	endSnap   *reply
	sessions  []string // the sessions earlier logins took
	// unanswered are the lines, by seq, that a run was stopped at before it had their answer.
	unanswered map[int]bool
}

// unanswered are the GETs of what a run was stopped at before it had its answer, by seq: the last cut by the run's own
// cancel, or answered a 401 that the run had yet to settle, and its tries before. Such lines tell nothing of the
// BMC, so a resume asks again. A run that asked for another resource had its answer. A probe is never sent again.
func unanswered(lines []capdir.Request) map[int]bool {
	out := map[int]bool{}
	var tries []*capdir.Request // of the resource last asked for
	stopped := func() {
		if n := len(tries); n > 0 && (tries[n-1].Error == cancelled || tries[n-1].Status == http.StatusUnauthorized) {
			for _, l := range tries {
				out[l.Seq] = true
			}
		}
		tries = nil
	}
	for i := range lines {
		l := &lines[i]
		if l.Phase == capdir.PhaseHealth && l.URL != serviceRoot && l.Status/100 == 2 && l.Error == "" {
			tries = nil // the credentials were still taken, so a 401 before it is the resource's own
		}
		if l.Method != "GET" || l.Phase == capdir.PhaseHealth {
			continue
		}
		if l.Phase == capdir.PhaseSession && l.URL == serviceRoot { // a run's first request
			stopped()
		}
		if len(tries) > 0 && (tries[0].Phase != l.Phase || tries[0].URL != l.URL) {
			tries = nil
		}
		if l.Phase != capdir.PhaseProbe {
			tries = append(tries, l)
		}
	}
	stopped()
	return out
}

func (s *state) byStep(lines []capdir.Request) (*prior, error) {
	p := &prior{startHost: map[string]*reply{}, probes: map[int]*capdir.Request{},
		pass2: map[string]*capdir.Request{}, endHost: map[string]*reply{}, unanswered: unanswered(lines)}
	var errs []error
	read := func(l *capdir.Request) *reply {
		rep, err := s.replyOf(l)
		errs = append(errs, err)
		return &rep
	}
	// Each system's body is cut as it is read, so no more than one is held at once.
	host := func(l *capdir.Request) *reply {
		rep := read(l)
		if rep.resp != nil {
			rep.resp.Body = hostFacts(rep.resp.Body)
		}
		return rep
	}
	for i := range lines {
		if l := &lines[i]; l.Phase == capdir.PhaseSession && l.Method == "GET" && l.URL == serviceRoot && l.Status != 0 &&
			!p.unanswered[l.Seq] {
			p.root = read(l)
			break
		}
	}
	collection, systems := defaultCollection, defaultSystems
	if p.root != nil && p.root.resp != nil {
		if c, sys, err := rootLinks(p.root.resp.Body); err == nil { // a refused root ended its run, which anchor sees
			collection, systems = c, sys
		}
	}
	after := false
	for i := range lines {
		l := &lines[i]
		switch {
		case l.Phase == capdir.PhaseCrawl:
			after = true
			p.crawl = append(p.crawl, *l) // an unanswered one too: replay holds its place
		case l.Phase == capdir.PhaseProbe:
			after = true
			p.probes[l.Seq] = l
		case p.unanswered[l.Seq]:
			after = after || l.Phase == capdir.PhasePass2
		case l.Phase == capdir.PhasePass2:
			after = true
			p.pass2[l.URL] = l
		case l.Phase == capdir.PhaseHost && !after && l.URL == systems: // the last answer, as the run takes after a retry
			p.members = read(l)
		case l.Phase == capdir.PhaseHost && !after:
			p.startHost[l.URL] = host(l)
		case l.Phase == capdir.PhaseHost:
			p.endHost[l.URL] = host(l)
		case l.Method == "POST":
			if path := s.loginPath(l); path != "" {
				p.sessions = append(p.sessions, path)
			}
		case l.Phase == capdir.PhaseSession && l.Method == "GET" && l.URL == collection && !after:
			p.startSnap = read(l)
		case l.Phase == capdir.PhaseSession && l.Method == "GET" && l.URL == collection && after:
			p.endSnap = read(l)
		}
	}
	if errors.Join(errs...) != nil {
		return nil, exit.Usagef("a line before the crawl cannot be read back")
	}
	return p, nil
}

// snapshotOf is the snapshot a read of the session collection records, own if it lists one of sessions, none of them
// the empty path of a run with no session.
func (s *state) snapshotOf(rep reply, sessions []string) *capdir.SessionCount {
	if !readBack(rep) {
		return &capdir.SessionCount{}
	}
	count, n, ids := collection(rep.resp.Body, s.r.Limits)
	if count != nil {
		n = *count
	}
	own := slices.ContainsFunc(ids, func(id string) bool { return id != "" && slices.Contains(sessions, id) })
	return &capdir.SessionCount{Count: n, Own: own}
}

// fitted is the token digests and hidden sessions a journal holds, within its bound on the lengths among all of
// them: the oldest tokens are dropped first, then the latest hidden sessions, each counted.
func fitted(tokens [][]journal.Digest, hidden []journal.Digest) (_ [][]journal.Digest, _ []journal.Digest, out, lost int) {
	for lengths(append(slices.Clone(tokens), hidden)) > journal.MaxLengths {
		if len(tokens) > 0 {
			tokens, out = tokens[1:], out+1
			continue
		}
		hidden, lost = hidden[:len(hidden)-1], lost+1
	}
	return tokens, hidden, out, lost
}

// stored is d as a journal holds it.
func stored(d credential.Digest) journal.Digest {
	return journal.Digest{Len: d.Len, MAC: hex.EncodeToString(d.MAC[:])}
}

// digestsOf is ds as the scrub takes them; the reader checked each.
func digestsOf(ds []journal.Digest) []credential.Digest {
	out := make([]credential.Digest, len(ds))
	for i, d := range ds {
		mac, _ := hex.DecodeString(d.MAC)
		out[i] = credential.Digest{Len: d.Len, MAC: [16]byte(mac)}
	}
	return out
}

// builtHere says whether a capture's tool text names the capture tool of this build.
func builtHere(text string) bool {
	tool, ver, err := marker.Parse(text)
	return err == nil && tool == marker.Capture && ver == version.String()
}
