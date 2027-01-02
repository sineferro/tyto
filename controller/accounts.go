// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
)

const (
	maxPolicy   = 1 << 20 // the most a captured length, count or number of seconds may be and still be used
	maxFailures = maxPolicy
	maxNextID   = 1 << 31
)

// policy is the password policy and the lockout in force. A zero bound is not held, and a zero threshold or
// duration locks nothing out.
type policy struct {
	min, max             int
	threshold            int
	duration, resetAfter time.Duration
}

// policyNames are the account service's members that hold the policy.
var policyNames = []string{"MinPasswordLength", "MaxPasswordLength", "AccountLockoutThreshold", "AccountLockoutDuration",
	"AccountLockoutCounterResetAfter"}

// capturedPolicy is each policy value src's account service captured, by name. A value that is not a whole number
// within bounds is taken as not captured.
func capturedPolicy(src Recorded) map[string]int {
	got := map[string]int{}
	res, ok := src.Captured(accountService)
	if !ok || res.Status/100 != 2 || len(res.Body) > maxPrivileges {
		return got
	}
	pairs, _ := membersOf(res.Body)
	for _, m := range pairs {
		if n, v := counted(m.raw, 0, maxPolicy); v == Passed {
			got[m.key] = n
		}
	}
	return got
}

// policyOf is the policy got holds, and whether its minimum length is above a held maximum, which leaves both
// unheld.
func policyOf(got map[string]int) (policy, bool) {
	p := policy{min: got["MinPasswordLength"], max: got["MaxPasswordLength"], threshold: got["AccountLockoutThreshold"],
		duration:   time.Duration(got["AccountLockoutDuration"]) * time.Second,
		resetAfter: time.Duration(got["AccountLockoutCounterResetAfter"]) * time.Second}
	clash := p.max > 0 && p.min > p.max
	if clash {
		p.min, p.max = 0, 0
	}
	return p, clash
}

// values are the policy values the capture holds, with each value at gives in its place.
func (t *table) values(at func(Place) (json.RawMessage, bool)) map[string]int {
	got := maps.Clone(t.captured)
	for _, name := range policyNames {
		pl := Place{accountService, "/" + name}
		if raw, ok := at(pl); ok {
			if n, v := setTo(pl, raw); v == Passed {
				got[name] = n
			}
		}
	}
	return got
}

// policy is the policy in force: the captured one with the store's values in their places.
func (t *table) policy() policy { return t.policyIn(t.kept()) }

// policyIn is the policy with what store holds of it.
func (t *table) policyIn(store []StoredValue) policy {
	p, _ := policyOf(t.values(lookup(store)))
	return p
}

// readLinks are the account collection and the role collection src's account service names. The collection is
// taken only directly below the account service and apart from its other links, so no link can hand another
// resource to the account model.
func readLinks(src Recorded) (accounts, roles string) {
	type link struct {
		ID string `json:"@odata.id"`
	}
	type links struct {
		Accounts link `json:"Accounts"`
		Roles    link `json:"Roles"`
		Map      link `json:"PrivilegeMap"`
	}
	var l links
	if svc, ok := src.Captured(accountService); ok && strictly(svc.Body, &l) != nil {
		l = links{}
	}
	roles = cmp.Or(strings.TrimSuffix(l.Roles.ID, "/"), accountService+"/Roles")
	accounts = strings.TrimSuffix(l.Accounts.ID, "/")
	rest, below := strings.CutPrefix(accounts, accountService+"/")
	if !below || rest == "" || strings.Contains(rest, "/") || accounts == roles ||
		accounts == strings.TrimSuffix(l.Map.ID, "/") {
		accounts = ""
	}
	return accounts, roles
}

// unshown says whether r is a character a password may not hold: one no login could present.
func unshown(r rune) bool {
	return r < 0x20 || r >= 0x7f && r <= 0x9f || r == utf8.RuneError
}

// misleading says whether r is a character a name may not hold: one a login could not present, or one that shows
// as nothing, or as a blank, and so makes a name read as another. Default-ignorable code points are the format
// characters, the variation selectors and the others Unicode names; the Braille blank is ignorable by no property.
func misleading(r rune) bool {
	return unshown(r) || r == 0x2028 || r == 0x2029 || r == 0x2800 ||
		unicode.In(r, unicode.Cf, unicode.Co, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point,
			unicode.Noncharacter_Code_Point)
}

// validName says whether s may name an account. A colon is refused as Basic credentials end the name at one.
func validName(s string) bool {
	if s == "" || len(s) > maxCredential || !utf8.ValidString(s) || strings.Contains(s, ":") ||
		strings.ContainsFunc(s, misleading) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	return !unicode.IsSpace(first) && !unicode.Is(unicode.M, first) && !unicode.IsSpace(last)
}

// ErrAccountName is an account configured under a name that makes no path, on a controller that names accounts by their users.
var ErrAccountName = errors.New("controller: the user name of an account it is configured with makes no path, " +
	"which its family names accounts by")

// names says whether s may name an account of t: a valid name, and where accounts are named by their users one that is a
// segment of a path as it is written, with nothing to escape.
func (t *table) names(s string) bool {
	return validName(s) && (!t.rules.ByName || s != "." && s != ".." && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
			!strings.ContainsRune("-._~!$&'()*+,;=@", r)
	}))
}

// segment is the last segment of a's path, and its Id: its name where t names accounts by their users, else its number. It
// requires t.mu held.
func (t *table) segment(a *account) string {
	if t.rules.ByName {
		return a.name
	}
	return a.id
}

// at is the account whose path ends in segment. It requires t.mu held.
func (t *table) at(segment string) *account {
	return first(t.accounts, func(a *account) bool { return t.segment(a) == segment })
}

// validPassword says whether s is a password a login could present that the policy allows, counted in characters.
func (t *table) validPassword(s string) bool {
	if s == "" || len(s) > maxCredential || !utf8.ValidString(s) || strings.ContainsFunc(s, unshown) {
		return false
	}
	n, p := utf8.RuneCountInString(s), t.policy()
	return n >= p.min && (p.max == 0 || n <= p.max)
}

// topOf is the property a write's pointer names at the top of the body, unescaped, and whether the pointer goes
// deeper: any token after the first does, an empty one included.
func topOf(pointer string) (top string, deeper bool) {
	tokens, _ := jsondoc.Tokens(pointer)
	if len(tokens) == 0 {
		return "", false
	}
	return tokens[0], len(tokens) > 1
}

// text is v when it is one JSON string the view's own rules would read; a lone surrogate would otherwise decode
// to U+FFFD.
func text(v json.RawMessage) (string, bool) {
	var s string
	if len(v) == 0 || v[0] != '"' || !redfish.Patchable(v) || jsondoc.Decode(v, &s) != nil {
		return "", false
	}
	return s, true
}

// knownRole says whether role names a role this controller holds. It is checked before held joins it into a path.
func (s *Sim) knownRole(role string) bool {
	if role == "" || strings.ContainsAny(role, "/?#%\\") || strings.Contains(role, "..") ||
		strings.ContainsFunc(role, misleading) || !utf8.ValidString(role) {
		return false
	}
	return len(s.held(role)) > 0
}

func satisfied(sets [][]string, held []string) bool {
	return slices.ContainsFunc(sets, func(set []string) bool { return len(set) > 0 && covers(held, set) })
}

// covers says whether held holds every privilege of want.
func covers(held, want []string) bool {
	return !slices.ContainsFunc(want, func(p string) bool { return !slices.Contains(held, p) })
}

func (s *Sim) accountsCollection(path string) bool {
	return s.accts != "" && (path == s.accts || path == s.accts+"/")
}

// accountMember is the last segment of the path of an account that path is, in either slash form.
func (s *Sim) accountMember(path string) (string, bool) {
	if s.accts == "" {
		return "", false
	}
	id, ok := strings.CutPrefix(path, s.accts+"/")
	id = strings.TrimSuffix(id, "/")
	return id, ok && id != "" && !strings.Contains(id, "/")
}

// mayAccount judges p's write to the account collection or one of its members; handled is false for any other
// write. ConfigureSelf grants an account only itself, ConfigureUsers manages any account, and no one reaches an
// account whose role holds a privilege they lack. It requires t.mu held.
func (s *Sim) mayAccount(p principal, r *Request) (ok, handled bool) {
	if s.writeRules == nil || s.accts == "" {
		return false, false
	}
	held := s.held(p.role)
	sets := func(entity, method string, def [][]string) [][]string { return s.needed(entity, method, r.Path, def) }
	users := [][]string{{"ConfigureUsers"}}
	if s.accountsCollection(r.Path) && r.Method == http.MethodPost {
		return satisfied(sets("ManagerAccountCollection", "POST", users), held), true
	}
	id, member := s.accountMember(r.Path)
	if !member {
		return false, false
	}
	a := s.table.at(id)
	own := a != nil && a.name == p.user
	reach := a == nil || own || covers(held, s.held(a.role))
	manager := slices.Contains(held, "ConfigureUsers")
	switch r.Method {
	case http.MethodDelete:
		return satisfied(sets("ManagerAccount", "DELETE", users), held) && reach, true
	case http.MethodPatch:
		if !manager && slices.ContainsFunc(setProps(r.Write), func(x Property) bool {
			return x.Pointer == "/RoleId" || strings.HasPrefix(x.Pointer, "/RoleId/")
		}) {
			return false, true
		}
		granted := sets("ManagerAccount", "PATCH", [][]string{{"ConfigureUsers"}, {"ConfigureSelf"}})
		if !own {
			granted = others(granted)
		}
		return (manager || satisfied(granted, held)) && reach, true
	}
	return false, false
}

// inAccounts says whether path is the account collection or one of its members, where the controller serves its own accounts
// there: one that does not model writes answers as the capture does.
func (s *Sim) inAccounts(path string) bool {
	_, member := s.accountMember(path)
	return s.writeRules != nil && s.table != nil && (member || s.accountsCollection(path))
}

// accountAt is what a GET of the account collection or one of its members at path reads, and whether there is one there.
func (s *Sim) accountAt(path string, now time.Time) (body []byte, held bool) {
	if s.accountsCollection(path) {
		return s.listAccounts(now).Body, true
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	id, _ := s.accountMember(path)
	a := s.table.at(id)
	if a == nil {
		return nil, false
	}
	body, _ = s.accountShown(a)
	return body, true
}

func (t *table) byID(id string) *account {
	return first(t.accounts, func(a *account) bool { return a.id == id })
}

// serveAccounts answers a request of the account collection or one of its members, past authentication, the role
// check and the write gates. It reports false for any other request, and on a controller that does not model
// writes, which answers as the capture does.
func (s *Sim) serveAccounts(r *Request, p principal, now time.Time) (Answer, bool) {
	if !s.inAccounts(r.Path) {
		return Answer{}, false
	}
	if s.accountsCollection(r.Path) {
		switch r.Method {
		case http.MethodGet:
			return s.listAccounts(now), true
		case http.MethodPost:
			return s.createAccount(r, p, now), true
		}
		return Answer{}, false
	}
	id, _ := s.accountMember(r.Path)
	t := s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.at(id)
	if a == nil {
		return s.missing(r.Path, now), true
	}
	f := s.writeRules.Forms
	switch r.Method {
	case http.MethodGet:
		return s.accountAnswer(http.StatusOK, a, now), true
	case http.MethodDelete:
		if a.configured {
			return s.disallowed(r.Method, "GET, PATCH", now), true
		}
		if a.id == p.id && !t.rules.DeleteOwn {
			return s.form(t.rules.Forbidden, r.Path, now), true // no client deletes the account it is known by
		}
		t.delete(a)
		return s.reply(f.Done.V, now, ""), true
	case http.MethodPatch:
		return s.changePassword(r, a, now), true
	case http.MethodPut, http.MethodPost:
		s.record(r.Method, r.Path, "")
		return s.disallowed(r.Method, "GET, PATCH, DELETE", now), true
	}
	return Answer{}, false
}

// disallowed is the refusal of method on an account resource that allows only allow.
func (s *Sim) disallowed(method, allow string, now time.Time) Answer {
	a := s.notAllowed(method, Resource{Header: []wire.Header{{Name: "Allow", Value: allow}}})
	a.Header = s.dated(a.Header, now)
	return a
}

// changePassword lands a PATCH of a's password, the one account property a PATCH may set. A refusal never echoes
// the value. It requires t.mu held.
func (s *Sim) changePassword(r *Request, a *account, now time.Time) Answer {
	f := s.writeRules.Forms
	shown, tag := s.accountShown(a)
	if tags, n := joined(r.Header, "If-Match"); n > 0 && f.Precondition.V != (profile.Refusal{}) && !redfish.TagNamed(tags, tag) {
		return s.reply(f.Precondition.V, now, "")
	}
	body := setProps(r.Write)
	if len(body) == 0 {
		return s.reply(f.Malformed.V, now, "")
	}
	props, _ := asked(shown, body)
	if len(props) == 0 {
		return s.reply(f.Done.V, now, "")
	}
	var raw json.RawMessage
	for _, x := range props {
		top, deeper := topOf(x.Pointer)
		if top != "Password" {
			s.record(r.Method, r.Path, top)
			return s.reply(f.NotWritable.V, now, top, top)
		}
		if deeper {
			return s.reply(f.TypeError.V, now, top, "", top)
		}
		raw = x.Value
	}
	if len(raw) == 0 || raw[0] != '"' {
		return s.reply(f.TypeError.V, now, "Password", "", "Password")
	}
	password, ok := text(raw)
	if !ok || !s.table.validPassword(password) {
		return s.reply(f.Format.V, now, "Password", "", "Password")
	}
	s.table.setPassword(a, s.table.secretOf(password), s.writeRules.KeepSessions)
	return s.reply(f.Done.V, now, "")
}

// setPassword gives a a password, and ends its sessions unless those over Redfish are kept. It requires t.mu held.
func (t *table) setPassword(a *account, set secret, keep bool) {
	if !sameSecret(set, a.password) {
		a.changes++
	}
	a.password, a.failures = set, 0
	if !keep {
		t.dropOf(a)
	}
}

// end ends every session of a. It requires t.mu held.
func (t *table) end(a *account) {
	a.changes++
	t.dropOf(a)
}

// delete deletes a. It requires t.mu held.
func (t *table) delete(a *account) {
	t.accounts = slices.DeleteFunc(t.accounts, func(x *account) bool { return x == a })
	t.dropOf(a)
}

// taken says whether an account other than a has the name. It requires t.mu held.
func (t *table) taken(name string, a *account) bool {
	return slices.ContainsFunc(t.accounts, func(b *account) bool { return b != a && strings.EqualFold(b.name, name) })
}

// add adds a under the next id. It requires t.mu held.
func (t *table) add(a *account) {
	a.id = strconv.Itoa(t.nextID)
	t.nextID++
	t.accounts = append(t.accounts, a)
}

// accountTags is how the accounts are tagged: in their heads, and in their bodies too.
type accountTags struct{ head, body bool }

// accountTagsOf is how src, whose account collection is at path, has its accounts tagged, as it has the first that it holds:
// in their heads alone where it holds none.
func accountTagsOf(src Recorded, path string) accountTags {
	coll, _ := src.Captured(path)
	for _, m := range memberItems(coll.Body) {
		if res, ok := src.Captured(memberID(m)); ok && res.Status/100 == 2 {
			tag, _ := header(res.Header, "ETag")
			_, repeats := bodyTag(res.Body)
			return accountTags{tag != "", repeats}
		}
	}
	return accountTags{head: true}
}

// accountTypes are the services that a may use, or those that the capture holds of the account at path. It requires t.mu held.
func (s *Sim) accountTypes(path string, a *account) []string {
	var captured struct {
		Types []string `json:"AccountTypes"`
	}
	res, ok := s.src.Captured(path)
	if ok && res.Status/100 == 2 && strictly(res.Body, &captured) == nil && captured.Types != nil {
		return captured.Types
	}
	if s.overIPMI(a) {
		return []string{"Redfish", "IPMI"}
	}
	return []string{"Redfish"}
}

// accountAnswer is an answer of status that shows a. It requires t.mu held.
func (s *Sim) accountAnswer(status int, a *account, now time.Time) Answer {
	body, tag := s.accountShown(a)
	h := s.dated(typed(s.src.Head(), profile.Redfish), now)
	if tag != "" {
		h = append(untagged(h), wire.Header{Name: "ETag", Value: tag})
	}
	return Answer{Status: status, Header: h, Body: body}
}

// accountShown is what an account reads as, never its password or its digest, and its tag, "" for none. The tag is of what the
// body shows, by whichever surface that came to be. It requires t.mu held.
func (s *Sim) accountShown(a *account) (body []byte, tag string) {
	type ref struct {
		ID string `json:"@odata.id"`
	}
	type links struct {
		Role ref `json:"Role"`
	}
	id := s.table.segment(a)
	path := s.accts + "/" + id
	shown := struct { // strings, bools and a null only
		Type     string    `json:"@odata.type"`
		ODataID  string    `json:"@odata.id"`
		Tag      string    `json:"@odata.etag,omitempty"`
		ID       string    `json:"Id"`
		Name     string    `json:"Name"`
		UserName string    `json:"UserName"`
		RoleID   string    `json:"RoleId"`
		Enabled  bool      `json:"Enabled"`
		Locked   bool      `json:"Locked"`
		Password *struct{} `json:"Password"` // never set: an account's password is never shown
		Types    []string  `json:"AccountTypes"`
		Links    links     `json:"Links"`
	}{Type: "#ManagerAccount.v1_14_2.ManagerAccount", ODataID: path, ID: id, Name: "User Account",
		UserName: a.name, RoleID: a.role, Enabled: a.enabled, Locked: s.table.now().Before(a.lockedTo),
		Types: s.accountTypes(path, a), Links: links{ref{s.roles + "/" + a.role}}}
	body, _ = json.Marshal(shown)
	if !s.acctTags.head {
		return body, ""
	}
	tag = s.ownTag(path, "", nil, body) // never the captured one, which is of another body
	if s.acctTags.body || s.inBody(path) {
		shown.Tag = tag
		body, _ = json.Marshal(shown)
	}
	return body, tag
}

// listAccounts is the account collection: every account, configured and created, under a tag of its own body where
// the captured one came tagged or none was captured. The body repeats the tag where the captured one repeats its own.
func (s *Sim) listAccounts(now time.Time) Answer {
	s.table.mu.Lock()
	ids := make([]string, len(s.table.accounts))
	for i, a := range s.table.accounts {
		ids[i] = s.accts + "/" + s.table.segment(a)
	}
	s.table.mu.Unlock()
	res, held := s.src.Captured(s.accts)
	body := listing(res.Body, []byte(`{}`), s.accts, ids, nil)
	captured, _ := header(res.Header, "ETag")
	tag := s.ownTag(s.accts, captured, res.Body, body)
	raw, ok := bodyTag(res.Body)
	stated := s.inBody(s.accts)
	if ok && (tag != captured || stated) || !held && stated {
		raw, _ = json.Marshal(tag) // a string
		ok = true
	}
	if ok {
		body = listing(res.Body, []byte(`{}`), s.accts, ids, raw)
	}
	h := untagged(res.Header)
	// A BMC that gave its collection no tag is served with none, as every resource captured untagged is.
	if captured != "" || !held {
		h = append(h, wire.Header{Name: "ETag", Value: tag})
	}
	return Answer{Status: http.StatusOK, Header: s.dated(h, now), Body: body}
}

// accountProps are the properties a create takes; the first three it must set.
var accountProps = []string{"UserName", "Password", "RoleId", "Enabled"}

// createAccount lands a create by p, or refuses it whole. A refusal never echoes a value, and one the account
// rules make is the model's own, never listed as unmodelled.
func (s *Sim) createAccount(r *Request, p principal, now time.Time) Answer {
	f := s.writeRules.Forms
	t := s.table
	if r.Write == nil {
		return s.reply(f.Malformed.V, now, "")
	}
	vals := map[string]json.RawMessage{}
	var unknown []string
	for _, x := range setProps(r.Write) {
		top, deeper := topOf(x.Pointer)
		switch {
		case !slices.Contains(accountProps, top):
			if !slices.Contains(unknown, top) {
				unknown = append(unknown, top)
			}
		case deeper:
			return s.reply(f.TypeError.V, now, top, "", top)
		default:
			vals[top] = x.Value
		}
	}
	for _, k := range accountProps {
		v, ok := vals[k]
		isBool := string(v) == "true" || string(v) == "false"
		if ok && (k == "Enabled" && !isBool || k != "Enabled" && (len(v) == 0 || v[0] != '"')) {
			return s.reply(f.TypeError.V, now, k, "", k)
		}
	}
	for _, k := range accountProps[:3] {
		if _, ok := vals[k]; !ok {
			return s.reply(f.Missing.V, now, k, k)
		}
	}
	user, ok := text(vals["UserName"])
	if !ok || !t.names(user) {
		return s.reply(f.Format.V, now, "UserName", "", "UserName")
	}
	role, ok := text(vals["RoleId"])
	if !ok || !s.knownRole(role) {
		return s.reply(f.NotInList.V, now, "RoleId", "", "RoleId")
	}
	if !covers(s.held(p.role), s.held(role)) {
		return s.form(t.rules.Forbidden, r.Path, now)
	}
	password, ok := text(vals["Password"])
	if !ok || !t.validPassword(password) {
		return s.reply(f.Format.V, now, "Password", "", "Password")
	}
	if len(unknown) > 0 {
		s.record(r.Method, r.Path, unknown...)
		return s.reply(f.NotWritable.V, now, unknown[0], unknown[0])
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.taken(user, nil) {
		return s.reply(f.Exists.V, now, "UserName", "ManagerAccount", "UserName", "")
	}
	if len(t.accounts) >= MaxAccounts {
		return s.reply(f.Limit.V, now, "")
	}
	a := &account{name: user, role: role, password: t.secretOf(password), enabled: string(vals["Enabled"]) != "false",
		user: t.freeUser(t.accounts), access: defaultAccess}
	t.add(a)
	made := s.accountAnswer(http.StatusCreated, a, now)
	made.Header = append(made.Header, wire.Header{Name: "Location", Value: s.accts + "/" + t.segment(a)})
	return made
}

// saved are every account as a snapshot keeps it, and the id the next create takes.
func (t *table) saved() ([]SavedAccount, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []SavedAccount
	for _, a := range t.accounts {
		c := SavedAccount{ID: a.id, UserName: a.name, RoleID: a.role, Configured: a.configured,
			Enabled: a.enabled, Digest: slices.Clone(a.password.d), Failures: a.failures, Failed: a.failed,
			LockedUntil: a.lockedTo, User: a.user, Key: a.password.key,
			HadKey: a.password.lost || !a.password.key.IsZero(), Size: a.password.size, Level: a.level, NoSOL: a.noSOL}
		if a.access != defaultAccess {
			c.Access = new(a.access)
		}
		out = append(out, c)
	}
	return out, t.nextID
}

// restorableAccounts are the accounts cs restore in t, which is either table, and the id the next create takes, or ErrDurable
// for any account this controller could not have saved. A configured account cs leaves out is restored as configured. Each
// lock and failure time moves by since, so that what was left of it carries on. A controller that does not model writes
// holds no accounts to restore, and answers nil.
func (s *Sim) restorableAccounts(t *table, cs []SavedAccount, next int, since time.Duration) ([]*account, int, error) {
	if t == nil || s.writeRules == nil {
		if len(cs) > 0 || next != 0 {
			return nil, 0, ErrDurable
		}
		return nil, 0, nil
	}
	t.mu.Lock()
	var out []*account
	for _, a := range t.accounts {
		if a.configured {
			c := *a
			c.reset()
			out = append(out, &c)
		}
	}
	t.mu.Unlock()
	if next < 0 || next > maxNextID {
		return nil, 0, ErrDurable
	}
	confs := len(out)
	next = max(next, confs+1)
	seen := map[string]bool{}
	for _, c := range cs {
		// Where the users of IPMI are apart each of them has its id, and no account has one. Joined, an account may have none:
		// the controller that saved it may have served no IPMI.
		if s.split() && (t == s.table) != (c.User == 0) {
			return nil, 0, ErrDurable
		}
		if len(c.Digest) != sha256.Size || c.Failures < 0 || c.Failures > maxFailures || !c.keepsIPMI() {
			return nil, 0, ErrDurable
		}
		if c.Configured {
			i := slices.IndexFunc(out[:confs], func(a *account) bool { return a.name == c.UserName })
			if i < 0 || seen[c.UserName] || out[i].id != c.ID || out[i].role != c.RoleID || c.Level != 0 ||
				!t.ipmi && !c.Enabled || t.ipmi && c.User != 0 && c.User != out[i].user {
				return nil, 0, ErrDurable
			}
			seen[c.UserName] = true
			a := out[i]
			a.enabled, a.access, a.noSOL = c.Enabled, t.accessOf(c), c.NoSOL
			a.password, a.failures, a.failed, a.lockedTo = t.restored(c, a.initial), c.Failures,
				shifted(c.Failed, since), shifted(c.LockedUntil, since)
			continue
		}
		n, err := strconv.Atoi(c.ID)
		if err != nil || strconv.Itoa(n) != c.ID || n <= 0 || n >= maxNextID || !t.names(c.UserName) ||
			!s.ranked(t, c) || slices.ContainsFunc(out, func(a *account) bool {
			return a.id == c.ID || strings.EqualFold(a.name, c.UserName)
		}) {
			return nil, 0, ErrDurable
		}
		user, ok := t.restoredUser(c, out)
		if !ok {
			return nil, 0, ErrDurable
		}
		out = append(out, &account{id: c.ID, name: c.UserName, role: c.RoleID, enabled: c.Enabled, user: user,
			access: t.accessOf(c), noSOL: c.NoSOL, level: c.Level, password: t.restored(c, secret{}), failures: c.Failures,
			failed: shifted(c.Failed, since), lockedTo: shifted(c.LockedUntil, since)})
		next = max(next, n+1)
	}
	if len(out) > MaxAccounts {
		return nil, 0, ErrDurable
	}
	return out, next, nil
}

// ranked says whether the account that c keeps, created in t, has what gives it its rights there: a role of this controller,
// or in a table of IPMI's own a level.
func (s *Sim) ranked(t *table, c SavedAccount) bool {
	if t == s.table {
		return c.Level == 0 && s.knownRole(c.RoleID)
	}
	return c.RoleID == "" && c.Level <= ipmi.PrivilegeOEM
}

// shifted is t by d, or none where t is none.
func shifted(t time.Time, d time.Duration) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Add(d)
}

// restore puts accounts in place. A session lasts only where its account comes back unchanged, so a
// restore never hands one account's session to another of the same name.
func (t *table) restore(accounts []*account, next int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.drop(func(x *session) bool {
		o, n := t.named(x.user), first(accounts, func(a *account) bool { return a.name == x.user })
		return o == nil || n == nil || o.id != n.id || o.role != n.role || o.enabled != n.enabled ||
			!sameSecret(n.password, o.password)
	})
	for _, n := range accounts {
		if o := t.byID(n.id); o != nil {
			n.changes = o.changes
			if o.enabled && !n.enabled || !sameSecret(n.password, o.password) {
				n.changes++
			}
		}
	}
	t.accounts, t.nextID = accounts, next
}

// reset puts a configured account back as it was configured.
func (a *account) reset() {
	a.enabled, a.access, a.noSOL = true, defaultAccess, false
	a.password, a.failures, a.failed, a.lockedTo = a.initial, 0, time.Time{}, time.Time{}
}

// factoryAccounts leaves only the configured accounts, as configured, in each table, and the IPMI channel and
// serial over LAN as stated.
func (s *Sim) factoryAccounts() {
	s.ipmi.channel.restore(nil)
	s.ipmi.serial.restore(nil)
	s.table.factory()
	if s.split() {
		s.ipmi.users.factory()
	}
}

func (t *table) factory() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.accounts = slices.DeleteFunc(t.accounts, func(a *account) bool { return !a.configured })
	for _, a := range t.accounts {
		a.reset()
	}
}
