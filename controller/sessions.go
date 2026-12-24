// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/internal/rfbody"
)

// MaxAccounts is the most accounts a controller holds, those it was configured with included.
const MaxAccounts = 16

const (
	sessionsPath  = rfbody.StandardSessions
	servicePath   = "/redfish/v1/SessionService"
	administrator = "Administrator"
)

// writers are the roles known to hold a write privilege, which may write where the privilege map says nothing; any
// other may not, whatever it is called.
var writers = map[string]bool{administrator: true, "Operator": true}

// writing says whether r is a write this controller takes: a PATCH it pins, or any write it judges, read or not.
func (s *Sim) writing(r *Request) bool {
	return s.pinWrites && r.Method == http.MethodPatch || s.writeRules != nil && (writes[r.Method] || r.Unread)
}

// open are the paths a GET may read without credentials.
var open = map[string]bool{"/redfish": true, "/redfish/v1": true, "/redfish/v1/": true, "/redfish/v1/$metadata": true,
	"/redfish/v1/odata": true}

var (
	errRules   = errors.New("controller: a session rule is not one a controller can keep")
	errClock   = errors.New("controller: a controller needs the node's clock")
	errWriteID = errors.New("controller: writes need the controller's id, given by WithBootTime")
	errTimeout = errors.New("controller: a session timeout is not positive")
)

type account struct {
	id, name, role   string // it has no role where IPMI made it in a table of its own
	password         secret
	enabled          bool
	configured       bool
	initial          secret // a configured account's password as configured
	failures         int
	failed, lockedTo time.Time
	user             uint8          // its IPMI user id, 0 where the controller serves no IPMI
	access           uint8          // the bits of its access over IPMI
	noSOL            bool           // it may not activate serial over LAN
	level            ipmi.Privilege // its highest level over IPMI, where it has no role to give it one
	// changes is the times it was disabled, renamed, or given another password. A factory default counts nothing, and a new
	// controller starts this anew: each ends every IPMI session.
	changes uint64
}

type session struct {
	id, user string
	key      [32]byte // the digest of its token
	last     time.Time
}

// table is a controller's sessions and its request log, which one lock keeps whole: every change to either is
// made by the one holder of that lock.
type table struct {
	seed     []byte
	accounts []*account
	captured map[string]int       // the captured policy values, by name
	kept     func() []StoredValue // the configuration store as it stands
	nextID   int
	unknown  secret // compared against when a login names no account, so a guess costs the same either way
	rules    ruleSet
	ipmi     bool // these are the users of IPMI
	levels   map[string]ipmi.Privilege
	// unauthorized is the Unauthorized body cut where it names its path, so an answer names the request's there.
	unauthorized [][]byte
	// now reads the node clock. It is read only under mu, so no request stamps the table with a time older than one
	// another has written.
	now func() time.Time

	mu       sync.Mutex
	override time.Duration
	made     uint64
	live     []*session // in the order they were made
	byKey    map[[32]byte]*session
	lost     int // the most EndSessions was given
	log      []*logged
	logBytes int
	dropped  int    // entries the log gave way to newer ones
	arrivals uint64 // the requests of every surface that have come
}

type logged struct {
	LogEntry
	came uint64 // its place among the requests of every surface
	done bool
}

// ruleSet is the family's session limits and the forms its refusals take, as the controller answers them.
type ruleSet struct {
	Cap          int
	Timeout      time.Duration
	Unauthorized Answer
	LoginRefused Answer
	Refused      Answer
	NotFound     Answer
	Malformed    Answer
	Forbidden    Answer
	Logout       Answer
	Session      profile.Named
	Token        profile.Token
	Collection   []byte
	DeleteOwn    bool
}

func profiled(a profile.Value[profile.Answer]) Answer {
	return Answer{Status: a.V.Status, Header: headers(a.V.Headers), Body: []byte(a.V.Body)}
}

func headers(hs [][]string) []wire.Header {
	var out []wire.Header
	for _, h := range hs {
		out = append(out, wire.Header{Name: h[0], Value: h[1]})
	}
	return out
}

func ruleSetOf(p profile.Sessions) ruleSet {
	return ruleSet{Cap: p.Cap.V, Timeout: p.Timeout.V, Unauthorized: profiled(p.Unauthorized),
		LoginRefused: profiled(p.LoginRefused), Refused: profiled(p.Full), NotFound: profiled(p.NotFound),
		Malformed: profiled(p.Malformed), Forbidden: profiled(p.Forbidden), Logout: profiled(p.Logout),
		Session: p.Session.V, Token: p.Token.V, Collection: []byte(p.Collection.V),
		DeleteOwn: p.DeleteOwnAccount.V}
}

// newTable is the table of the accounts, and of the users of IPMI where is, which is nil for none, does not split them.
func newTable(ss Sessions, is *IPMISettings, src Recorded, now func() time.Time) (*table, error) {
	r := ruleSetOf(ss.Profile)
	if len(ss.Accounts) > MaxAccounts {
		return nil, errRules
	}
	for i, a := range ss.Accounts {
		if slices.ContainsFunc(ss.Accounts[:i], func(b Account) bool { return strings.EqualFold(b.UserName, a.UserName) }) {
			return nil, errRules
		}
	}
	if r.Cap <= 0 || r.Timeout <= 0 || r.Unauthorized.Status/100 != 4 || !printable(r.Token) ||
		r.Logout.Status/100 != 2 || r.Session.Type == "" || r.Session.Name == "" || len(r.Collection) > maxService ||
		!wholeObject(r.Collection) {
		return nil, errRules
	}
	seed := slices.Clone(ss.Seed)
	if len(seed) == 0 {
		seed = make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
	}
	unknown := derive(unknownLabel, seed, 0)
	t := &table{seed: seed, rules: r, byKey: map[[32]byte]*session{}, now: now, unknown: secret{d: unknown[:]},
		unauthorized: [][]byte{r.Unauthorized.Body}}
	if is != nil && !is.SplitUsers {
		t.ipmi, t.levels = true, is.Levels
	}
	if ss.UnauthorizedPath != "" {
		t.unauthorized = cut(r.Unauthorized.Body, ss.UnauthorizedPath)
	}
	t.configure(ss.Accounts)
	t.captured = capturedPolicy(src)
	return t, nil
}

// configure gives an empty table the accounts the controller is configured with.
func (t *table) configure(accounts []Account) {
	for i, a := range accounts {
		password := t.secretOf(a.Password)
		t.accounts = append(t.accounts, &account{id: strconv.Itoa(i + 1), name: a.UserName, role: a.RoleID,
			password: password, initial: password, enabled: true, configured: true, user: t.freeUser(t.accounts),
			access: defaultAccess})
	}
	t.nextID = len(accounts) + 1
}

func jsonText(s string) []byte {
	b, _ := json.Marshal(s) // a string
	return b[1 : len(b)-1]
}

// pathByte says whether c may go on a path, so a path followed by it names a longer one.
func pathByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/-_~%", c) >= 0
}

// cut is body in pieces at each place it names path whole, as a JSON string holds it.
func cut(body []byte, path string) [][]byte {
	at := jsonText(path)
	var parts [][]byte
	rest := body
	for {
		i := bytes.Index(rest, at)
		for i >= 0 && i+len(at) < len(rest) && pathByte(rest[i+len(at)]) {
			j := bytes.Index(rest[i+1:], at)
			if j < 0 {
				i = -1
				break
			}
			i += 1 + j
		}
		if i < 0 {
			return append(parts, rest)
		}
		parts = append(parts, rest[:i])
		rest = rest[i+len(at):]
	}
}

// Names says whether body names path whole, as a family's error names the path it answers.
func Names(body []byte, path string) bool { return path != "" && len(cut(body, path)) > 1 }

// CapturedTimeout is the SessionTimeout src captured, when its SessionService answer holds a usable one: a whole
// positive count of seconds, once, in a body that is one object of bounded size.
func CapturedTimeout(src Recorded) (time.Duration, bool) {
	res, ok := src.Captured(servicePath)
	if !ok || res.Status/100 != 2 || len(res.Body) > maxService {
		return 0, false
	}
	text, ok := topLevel(res.Body, "SessionTimeout")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(string(text), 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/int64(time.Second) {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

// timeout is the idle timeout in force: the operator's, else one a write set, else the controller's own.
func (t *table) timeout() time.Duration {
	if t.override > 0 {
		return t.override
	}
	if raw, ok := lookup(t.kept())(timeoutAt); ok {
		if n, v := setTo(timeoutAt, raw); v == Passed {
			return time.Duration(n) * time.Second
		}
	}
	return t.rules.Timeout
}

// expire drops every session idle for the timeout. It requires t.mu held.
func (t *table) expire(now time.Time) {
	d := t.timeout()
	t.drop(func(x *session) bool { return now.Sub(x.last) >= d })
}

func (t *table) setTimeout(d time.Duration) error {
	if d <= 0 {
		return errTimeout
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.override = d
	return nil
}

// arrive logs r as taken now, oldest entries giving way to keep the log within its bounds, and counts those that do.
// An entry keeps a prefix of each of its method, path and query, so that no few requests, sent before any
// credential is checked, can push every other one out.
func (t *table) arrive(r *Request, auth string) *logged {
	t.mu.Lock()
	defer t.mu.Unlock()
	clip := func(s string) string { return s[:min(len(s), maxLogField)] }
	t.arrivals++
	e := &logged{LogEntry: LogEntry{Method: clip(r.Method), Path: clip(r.Path), RawQuery: clip(r.RawQuery), Auth: auth,
		At: t.now(), Fault: r.Fault}, came: t.arrivals}
	t.log = append(t.log, e)
	t.logBytes += size(e.LogEntry)
	drop := 0
	for len(t.log)-drop > maxLog || t.logBytes > maxLogBytes && drop < len(t.log) {
		t.logBytes -= size(t.log[drop].LogEntry)
		drop++
	}
	clear(t.log[:drop]) // the array under the log holds no entry the log has dropped
	t.log = t.log[drop:]
	t.dropped += drop
	return e
}

func size(e LogEntry) int {
	return len(e.Method) + len(e.Path) + len(e.RawQuery) + len(e.Auth) + len(e.Fault)
}

func (t *table) finish(e *logged, status int, pinned bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e.Status, e.Done, e.Pinned, e.done = status, t.now(), pinned, true
}

func (t *table) entries() []LogEntry {
	es := t.answered()
	out := make([]LogEntry, 0, len(es))
	for _, e := range es {
		out = append(out, e.LogEntry)
	}
	return out
}

// answered are the entries of the log that are done.
func (t *table) answered() []logged {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]logged, 0, len(t.log))
	for _, e := range t.log {
		if e.done {
			out = append(out, *e)
		}
	}
	return out
}

// principal is who a request's credentials name: an account, by its id, with the role it has as they are read.
type principal struct{ id, user, role string }

func (a *account) principal() principal { return principal{a.id, a.name, a.role} }

// login is the account user and password name, if they name one. A user no account holds costs a comparison all
// the same.
func (t *table) login(user, password string) (principal, bool) {
	if a := t.named(user); a != nil {
		right := sameSecret(digested(password), a.password)
		return a.principal(), t.judge(a, right)
	}
	sameSecret(digested(password), t.unknown)
	return principal{}, false
}

func (t *table) named(user string) *account {
	return first(t.accounts, func(a *account) bool { return a.name == user })
}

// shut says whether the account lets no login in, whatever its password.
func (a *account) shut(now time.Time) bool { return !a.enabled || now.Before(a.lockedTo) }

// judge applies the lockout to a login of a whose password was right or not, and says whether it is let in. A
// failure while locked neither counts nor lengthens the lock, and a lock starts the count again. It requires t.mu
// held.
func (t *table) judge(a *account, right bool) bool {
	now := t.now()
	if a.shut(now) {
		return false
	}
	if right {
		a.failures = 0
		return true
	}
	p := t.policy()
	if p.threshold <= 0 || p.duration <= 0 {
		return false
	}
	if a.failures > 0 && p.resetAfter > 0 && now.Sub(a.failed) >= p.resetAfter {
		a.failures = 0
	}
	a.failures++
	a.failed = now
	if a.failures >= p.threshold {
		a.lockedTo = now.Add(p.duration)
		a.failures = 0
	}
	return false
}

// credentials are what a request presents: the kind for the log, and its Authorization and X-Auth-Token values.
type credentials struct {
	kind                   string
	authorization, token   string
	authorizations, tokens int
}

func presented(h []wire.Header) credentials {
	var c credentials
	c.authorization, c.authorizations = header(h, "Authorization")
	c.token, c.tokens = header(h, "X-Auth-Token")
	scheme, _, _ := strings.Cut(c.authorization, " ")
	switch {
	case c.tokens > 0:
		c.kind = "token"
	case c.authorizations > 0 && strings.EqualFold(scheme, "Basic"):
		c.kind = "basic"
	case c.authorizations > 0:
		c.kind = "other"
	default:
		c.kind = "none"
	}
	return c
}

// authenticate is who c names now. A token's session is used, so its idle time starts again. It requires t.mu held.
func (t *table) authenticate(c credentials) (principal, bool) {
	switch {
	case c.authorizations+c.tokens != 1:
		return principal{}, false
	case c.authorizations == 1:
		user, password, ok := parseBasic(c.authorization)
		if !ok {
			return principal{}, false
		}
		return t.login(user, password)
	case len(c.token) > maxCredential:
		return principal{}, false
	}
	now := t.now()
	t.expire(now)
	s, ok := t.byKey[sha256.Sum256([]byte(c.token))]
	if !ok {
		return principal{}, false
	}
	a := t.named(s.user)
	if a == nil {
		return principal{}, false
	}
	s.last = now
	return a.principal(), true
}

// recognises says whether authenticate would let c in now, changing nothing: no failure counts, no session is used
// or expired. It requires t.mu held.
func (t *table) recognises(c credentials) bool {
	switch {
	case c.authorizations+c.tokens != 1:
		return false
	case c.authorizations == 1:
		user, password, ok := parseBasic(c.authorization)
		if !ok {
			return false
		}
		a := t.named(user)
		return a != nil && !a.shut(t.now()) && sameSecret(digested(password), a.password)
	case len(c.token) > maxCredential:
		return false
	}
	s, ok := t.byKey[sha256.Sum256([]byte(c.token))]
	return ok && t.now().Sub(s.last) < t.timeout() && t.named(s.user) != nil
}

// create makes a session from a login body: the body is read first, then the credentials, then the table's room.
func (t *table) create(body []byte, now time.Time) (*session, string, *Answer) {
	user, password, ok := parseLogin(body)
	if !ok {
		return nil, "", &t.rules.Malformed
	}
	p, ok := t.login(user, password)
	if !ok {
		return nil, "", &t.rules.LoginRefused
	}
	t.expire(now)
	if len(t.live) >= t.rules.Cap {
		return nil, "", &t.rules.Refused
	}
	t.made++
	id := idMAC(t.seed, t.made)
	token := printed(tokenMAC(t.seed, t.made), t.rules.Token)
	s := &session{id: hex.EncodeToString(id[:8]), user: p.user, key: sha256.Sum256([]byte(token)), last: now}
	t.live = append(t.live, s)
	t.byKey[s.key] = s
	return s, token, nil
}

// clear ends every session. It requires t.mu held.
func (t *table) clear() {
	t.live, t.byKey = nil, map[[32]byte]*session{}
}

func (t *table) find(id string) *session {
	return first(t.live, func(x *session) bool { return x.id == id })
}

// drop ends every session gone says. It requires t.mu held.
func (t *table) drop(gone func(*session) bool) {
	t.live = slices.DeleteFunc(t.live, func(x *session) bool {
		if gone(x) {
			delete(t.byKey, x.key)
			return true
		}
		return false
	})
}

func (t *table) remove(s *session) { t.drop(func(x *session) bool { return x == s }) }

// dropOf ends every session of a. It requires t.mu held.
func (t *table) dropOf(a *account) { t.drop(func(x *session) bool { return x.user == a.name }) }

// first is the first of list that is says, nil for none.
func first[T any](list []*T, is func(*T) bool) *T {
	if i := slices.IndexFunc(list, is); i >= 0 {
		return list[i]
	}
	return nil
}

// EndSessions ends every session, as the process that held them has lost what it held lost times in all. A count it was
// given before, or one below it, ends nothing, and a login its process read before the last loss opens no session.
func (s *Sim) EndSessions(lost int) {
	if s.table == nil {
		return
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	if lost > s.table.lost {
		s.table.lost = lost
		s.table.clear()
	}
}

// SessionCollection is the session collection the capture src holds: the one its root names, as
// rfbody.NamedSessions judges it, else the standard one.
func SessionCollection(src Recorded) string {
	for _, p := range []string{"/redfish/v1", "/redfish/v1/"} {
		root, ok := src.Captured(p)
		if !ok || root.Status/100 != 2 {
			continue
		}
		named, ok := rfbody.NamedSessions(root.Body, func(p string) ([]byte, bool) {
			r, ok := src.Captured(p)
			return r.Body, ok && r.Status/100 == 2
		})
		if ok {
			return named
		}
		break
	}
	return sessionsPath
}

// member is the session id path names in the session collection, if it names one.
func (s *Sim) member(path string) (string, bool) {
	for _, c := range []string{s.sessions, sessionsPath} {
		if id, ok := strings.CutPrefix(path, c+"/"); ok {
			return id, id != "" && !strings.Contains(id, "/")
		}
	}
	return "", false
}

// collection says whether path is the session collection, the one the capture names or the standard one.
func (s *Sim) collection(path string) bool {
	return slices.Contains([]string{s.sessions, s.sessions + "/", sessionsPath, sessionsPath + "/"}, path)
}

// InSessions says whether path is in the session collection, the one the capture names or the standard one, or
// below it, where no captured query answer is served: the sessions there are this controller's, not the capture's.
func InSessions(path, collection string) bool {
	under := func(c string) bool {
		n := len(c)
		return len(path) >= n && strings.EqualFold(path[:n], c) && (len(path) == n || path[n] == '/')
	}
	return under(sessionsPath) || under(collection)
}

// live is what the session table reads as at path, its collection or one of its sessions, as a GET answers it.
func (s *Sim) live(path string) ([]byte, bool) {
	t := s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expire(t.now())
	if s.collection(path) {
		_, body := s.listed()
		return body, true
	}
	id, ok := s.member(path)
	if !ok {
		return nil, false
	}
	found := t.find(id)
	if found == nil {
		return nil, false
	}
	return sessionBody(found, t.rules.Session, s.sessions), true
}

// listed is the head and body of the session collection's listing. It requires s.table.mu held.
func (s *Sim) listed() ([]wire.Header, []byte) {
	t := s.table
	ids := make([]string, len(t.live))
	for i, x := range t.live {
		ids[i] = s.sessions + "/" + x.id
	}
	res, captured := s.src.Captured(s.sessions)
	h := s.src.Head()
	if !captured || res.Status/100 != 2 {
		res.Body = nil
	} else {
		h = untagged(res.Header)
	}
	return h, listing(res.Body, t.rules.Collection, s.sessions, ids, nil)
}

// sessionBody is what a session reads as, typed and named as the family's are: never its token.
func sessionBody(s *session, as profile.Named, collection string) []byte {
	b, _ := json.Marshal(struct { // strings only
		ODataID   string `json:"@odata.id"`
		Type      string `json:"@odata.type"`
		SessionID string `json:"Id"`
		Name      string `json:"Name"`
		UserName  string `json:"UserName"`
	}{collection + "/" + s.id, as.Type, s.id, as.Name, s.user})
	return b
}

// listing is the session collection listing members: the captured collection's own members in their order with
// the list and its count in place, or the family's, named as collection, where the capture holds none to follow.
// Neither's tag or next page is kept, since they named another list; tag, where given, is written in the captured
// tag's place, or last where the listing holds none.
func listing(captured, family []byte, collection string, members []string, tag []byte) []byte {
	refs := make([]map[string]string, len(members))
	for i, m := range members {
		refs[i] = map[string]string{"@odata.id": m}
	}
	list, _ := json.Marshal(refs) // strings only
	count := strconv.Itoa(len(members))
	var pairs []pair
	err := redfish.ErrShape
	if len(captured) <= maxService {
		pairs, err = membersOf(captured)
	}
	if err != nil {
		pairs, _ = membersOf(family)
		for i, p := range pairs {
			if p.key == "@odata.id" {
				pairs[i].raw, _ = json.Marshal(collection) // a string
			}
		}
	}
	var b bytes.Buffer
	b.WriteByte('{')
	put := func(key string, raw []byte) {
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(key) // a string
		b.Write(k)
		b.WriteByte(':')
		b.Write(raw)
	}
	listed, counted, tagged := false, false, false
	for _, p := range pairs {
		switch p.key {
		case "Members":
			put(p.key, list)
			listed = true
		case "Members@odata.count":
			put(p.key, []byte(count))
			counted = true
		case tagName:
			if tag != nil {
				put(p.key, tag)
				tagged = true
			}
		case linkName:
		default:
			put(p.key, p.raw)
		}
	}
	if !listed {
		put("Members", list)
	}
	if !counted {
		put("Members@odata.count", []byte(count))
	}
	if tag != nil && !tagged {
		put(tagName, tag)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// pair is one member of an object, its value as written.
type pair struct {
	key string
	raw []byte
}

// membersOf is the members of the one object body is, in order, each name given once at any depth; it reports nothing
// for a body that is any other.
func membersOf(body []byte) ([]pair, error) {
	ms, err := redfish.Members(body)
	if err != nil {
		return nil, err
	}
	out := make([]pair, len(ms))
	for i, m := range ms {
		out[i] = pair{m.Name, body[m.Value.Start:m.Value.End]}
	}
	return out, nil
}

// wholeObject says whether body is one object, no name given twice.
func wholeObject(body []byte) bool {
	_, err := redfish.Members(body)
	return err == nil
}

// serveSessions answers a request that bears credentials and may reach the session table. It reports false when
// the request is not the table's to answer.
func (s *Sim) serveSessions(r *Request, c credentials) (Answer, bool, principal) {
	t := s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Method == http.MethodPost && s.collection(r.Path) {
		if r.Lost < t.lost {
			return Answer{Unanswered: true}, true, principal{}
		}
		now := t.now()
		made, token, refused := t.create(r.Body, now)
		if refused != nil {
			return s.form(*refused, r.Path, now), true, principal{}
		}
		h := append(s.dated(s.src.Head(), now), wire.Header{Name: "Location", Value: s.sessions + "/" + made.id},
			wire.Header{Name: "X-Auth-Token", Value: token})
		body := sessionBody(made, t.rules.Session, s.sessions)
		return Answer{Status: http.StatusCreated, Header: h, Body: body}, true, principal{}
	}
	p, ok := t.authenticate(c)
	now := t.now()
	if !ok {
		return t.unauthorised(s, r.Path, now), true, principal{}
	}
	id, isMember := s.member(r.Path)
	switch {
	case r.Method == http.MethodGet && s.collection(r.Path):
		t.expire(now)
		h, body := s.listed()
		return Answer{Status: http.StatusOK, Header: s.dated(h, now), Body: body}, true, p
	case !isMember || r.Method != http.MethodGet && r.Method != http.MethodDelete:
		if ok, handled := s.mayAccount(p, r); handled {
			if !ok {
				return s.form(t.rules.Forbidden, r.Path, now), true, p
			}
			return Answer{}, false, p
		}
		if s.writing(r) && !s.may(p.role, r) {
			return s.form(t.rules.Forbidden, r.Path, now), true, p
		}
		return Answer{}, false, p
	}
	t.expire(now)
	found := t.find(id)
	switch {
	case found == nil:
		return s.form(t.rules.NotFound, r.Path, now), true, p
	case r.Method == http.MethodGet:
		body := sessionBody(found, t.rules.Session, s.sessions)
		return Answer{Status: http.StatusOK, Header: s.dated(s.src.Head(), now), Body: body}, true, p
	case found.user != p.user && p.role != administrator:
		return s.form(t.rules.Forbidden, r.Path, now), true, p
	}
	t.remove(found)
	out := t.rules.Logout
	return Answer{Status: out.Status, Header: s.dated(out.Header, now), Body: slices.Clone(out.Body)}, true, p
}

// unauthorised is the family's unauthorised answer to a request for path, naming path where the form names one.
// It requires t.mu held.
func (t *table) unauthorised(s *Sim, path string, now time.Time) Answer {
	a := s.form(t.rules.Unauthorized, path, now)
	a.Body = bytes.Join(t.unauthorized, jsonText(path))
	return a
}

// form is the family's answer a: as it is given, but for a Date it holds, which is the clock's at now; a zero answer to a path
// not found is the controller's own.
func (s *Sim) form(a Answer, path string, now time.Time) Answer {
	if a.Status == 0 {
		return s.missing(path, now)
	}
	h := slices.Clone(a.Header)
	for i, x := range h {
		if strings.EqualFold(x.Name, "Date") {
			h[i].Value = s.clock.tell(now).UTC().Format(http.TimeFormat)
		}
	}
	return Answer{Status: a.Status, Header: h, Body: slices.Clone(a.Body)}
}

// untagged is a resource's head without its ETag, which named the captured body and not the one served.
func untagged(hs []wire.Header) []wire.Header {
	return slices.DeleteFunc(slices.Clone(hs), func(h wire.Header) bool { return strings.EqualFold(h.Name, "ETag") })
}
