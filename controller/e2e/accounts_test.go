// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
)

const acctsPath = accountService + "/Accounts"

// policy is what a tree's AccountService captures of the password policy and the lockout; a member left out is
// not captured.
type policy map[string]any

// Two units' policies, every value distinct, so no constant in the code passes for either.
var (
	policyA = policy{"MinPasswordLength": 8, "MaxPasswordLength": 20, "AccountLockoutThreshold": 3,
		"AccountLockoutDuration": 30, "AccountLockoutCounterResetAfter": 30}
	policyB = policy{"MinPasswordLength": 5, "MaxPasswordLength": 12, "AccountLockoutThreshold": 2,
		"AccountLockoutDuration": 90, "AccountLockoutCounterResetAfter": 45}
	policies = []policy{policyA, policyB}
)

// with is p with each named member replaced, or left out where its value is nil.
func (p policy) with(kv ...any) policy {
	out := policy{}
	for k, v := range p {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == nil {
			delete(out, kv[i].(string))
			continue
		}
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func (p policy) seconds(name string) time.Duration { return time.Duration(p[name].(int)) * time.Second }

// acctMap is the split map with the account entities a captured map names.
var acctMap = append(slices.DeleteFunc(slices.Clone(splitMap), func(m mapping) bool { return m.Entity == "ManagerAccount" }),
	mapping{Entity: "AccountService", OperationMap: map[string][]privSet{"GET": needs("Login"),
		"PATCH": needs("ConfigureUsers")}},
	mapping{Entity: "ManagerAccountCollection", OperationMap: map[string][]privSet{"GET": needs("Login"),
		"POST": needs("ConfigureUsers")}},
	mapping{Entity: "ManagerAccount", OperationMap: map[string][]privSet{"GET": needs("Login"),
		"PATCH": needs("ConfigureSelf"), "DELETE": needs("ConfigureUsers")}})

// acctRoles are the captured roles, with UserAdmin, which may manage accounts and nothing else.
var acctRoles = func() map[string][]string {
	out := map[string][]string{"UserAdmin": {"Login", "ConfigureUsers", "ConfigureSelf"}}
	for k, v := range capturedRoles {
		out[k] = v
	}
	return out
}()

// acctTree is the privilege tree with an account service capturing p, its account collection empty. With maps
// nil the service names no privilege map.
func acctTree(maps []mapping, roles map[string][]string, p policy) captured {
	tree := privilegeTree(maps, roles)
	svc := map[string]any{"@odata.type": "#AccountService.v1_19_0.AccountService", "@odata.id": accountService,
		"Id": "AccountService", "Accounts": map[string]string{"@odata.id": acctsPath},
		"Roles": map[string]string{"@odata.id": strings.TrimSuffix(rolesPath, "/")}}
	if maps != nil {
		svc["PrivilegeMap"] = map[string]string{"@odata.id": privilegeMap}
	}
	for k, v := range p {
		svc[k] = v
	}
	b, _ := json.Marshal(svc)
	tree[accountService] = allowing("GET, PATCH", string(b))
	accts := allowing("GET, POST", `{"@odata.type":"#ManagerAccountCollection.ManagerAccountCollection",`+
		`"@odata.id":"`+acctsPath+`","Name":"Accounts Collection","Members":[],"Members@odata.count":0}`)
	accts.Header = append(accts.Header, wire.Header{Name: "ETag", Value: `"c0"`})
	tree[acctsPath] = accts
	return tree
}

var (
	keeper     = controller.Account{UserName: "keeper-g", Password: "pw-g-1357", RoleID: "UserAdmin"}
	configured = []controller.Account{admin, admin2, viewer, operator, roleless, auditor, keeper}
)

// acctRig is a write rig over tree whose configured accounts include one that only manages accounts.
func acctRig(t *testing.T, f family, tree captured) *wrig {
	t.Helper()
	return writeRigOn(t, f, tree, controller.WithSessions(
		sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)))
}

// newAcct is a create's body, in the order a client sends it.
func newAcct(name, password, role string) string {
	b, _ := json.Marshal(struct {
		UserName string `json:"UserName"`
		Password string `json:"Password"`
		RoleID   string `json:"RoleId"`
		Enabled  bool   `json:"Enabled"`
	}{name, password, role, true})
	return string(b)
}

// enrol sends a create of name by who.
func (w *wrig) enrol(who controller.Account, name, password, role string) controller.Answer {
	w.t.Helper()
	return w.write("POST", acctsPath, newAcct(name, password, role), basicFor(who))
}

// enrolled creates name as the admin and is the member's path, failing the test unless it was created.
func (w *wrig) enrolled(name, password, role string) string {
	w.t.Helper()
	got := w.enrol(admin, name, password, role)
	loc := valueOf(got, "Location")
	if got.Status != http.StatusCreated || !strings.HasPrefix(loc, acctsPath+"/") ||
		strings.Contains(loc[len(acctsPath)+1:], "/") || loc == acctsPath+"/" {
		w.t.Fatalf("%s: create of %s = %d Location %q %q, want 201 and a member of the collection", w.f.name, name,
			got.Status, loc, got.Body)
	}
	return loc
}

func loginOf(user, password string) string {
	b, _ := json.Marshal(map[string]string{"UserName": user, "Password": password})
	return string(b)
}

func (w *wrig) sessionFor(user, password string) controller.Answer {
	w.t.Helper()
	return w.do("POST", sessionsPath, loginOf(user, password))
}

func (w *wrig) basicGet(user, password string) controller.Answer {
	w.t.Helper()
	return w.do("GET", systemsPath, "", basicRaw(user+":"+password))
}

// wantLogsIn fails unless user logs in with password by session and by Basic. The session is logged out again,
// so the table never fills.
func (w *wrig) wantLogsIn(what, user, password string) {
	w.t.Helper()
	got := w.sessionFor(user, password)
	if got.Status != http.StatusCreated {
		w.t.Errorf("%s: %s: session create = %d %q, want 201", w.f.name, what, got.Status, got.Body)
	} else if out := w.do("DELETE", valueOf(got, "Location"), "", bearing(valueOf(got, "X-Auth-Token"))); !twoXX(out.Status) {
		w.t.Fatalf("%s: %s: logout = %d", w.f.name, what, out.Status)
	}
	if got := w.basicGet(user, password); got.Status != http.StatusOK {
		w.t.Errorf("%s: %s: Basic GET = %d %q, want 200", w.f.name, what, got.Status, got.Body)
	}
}

// wantShutOut fails unless user is refused with password, by session and by Basic, in the forms a wrong password
// gets.
func (w *wrig) wantShutOut(what, user, password string) {
	w.t.Helper()
	if got := w.sessionFor(user, password); !isForm(got, w.f.rules.LoginRefused) {
		w.t.Errorf("%s: %s: session create = %d %q, want the login-refused form", w.f.name, what, got.Status, got.Body)
	}
	if got := w.basicGet(user, password); !isForm(got, w.f.rules.Unauthorized) {
		w.t.Errorf("%s: %s: Basic GET = %d %q, want the unauthorised form", w.f.name, what, got.Status, got.Body)
	}
}

func (w *wrig) wantForbidden(what string, got controller.Answer) {
	w.t.Helper()
	if !isForm(got, w.f.rules.Forbidden) {
		w.t.Errorf("%s: %s = %d %q, want the forbidden form", w.f.name, what, got.Status, got.Body)
	}
}

// wantPropRefusal fails unless got is the family's refusal f of property prop: its status, its message with the
// arguments an account refusal carries, which never echo a value, standing under the property's own key in an
// annotated family.
func (w *wrig) wantPropRefusal(what string, got controller.Answer, f profile.Value[profile.Refusal], prop string) {
	w.t.Helper()
	if got.Status != f.V.Status {
		w.t.Errorf("%s: %s = %d %q, want %d (%s)", w.f.name, what, got.Status, got.Body, f.V.Status, f.V.Message)
		return
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(got.Body, &body); err != nil {
		w.t.Errorf("%s: %s body %q: %v", w.f.name, what, got.Body, err)
		return
	}
	raw := body[prop+"@Message.ExtendedInfo"]
	if !w.f.forms.Annotated.V {
		var e map[string]json.RawMessage
		_ = json.Unmarshal(body["error"], &e)
		raw = e["@Message.ExtendedInfo"]
	}
	var infos []info
	if err := json.Unmarshal(raw, &infos); err != nil || len(infos) != 1 ||
		!strings.HasSuffix(infos[0].MessageID, "."+f.V.Message) {
		w.t.Errorf("%s: %s body %q, want one %s message of %s", w.f.name, what, got.Body, f.V.Message, prop)
		return
	}
	args := []string{"", prop}
	switch f.V.Message {
	case "ResourceAlreadyExists":
		args = []string{"ManagerAccount", prop, ""}
	case "PropertyMissing", "PropertyNotWritable":
		args = []string{prop}
	}
	if !slices.Equal(infos[0].MessageArgs, args) {
		w.t.Errorf("%s: %s arguments %q, want %q", w.f.name, what, infos[0].MessageArgs, args)
	}
}

// acctView is an account member as it reads.
type acctView struct {
	ODataID  string          `json:"@odata.id"`
	Type     string          `json:"@odata.type"`
	ID       string          `json:"Id"`
	UserName string          `json:"UserName"`
	RoleID   string          `json:"RoleId"`
	Enabled  *bool           `json:"Enabled"`
	Locked   *bool           `json:"Locked"`
	Password json.RawMessage `json:"Password"`
	Links    struct {
		Role struct {
			ID string `json:"@odata.id"`
		} `json:"Role"`
	} `json:"Links"`
}

func (w *wrig) member(loc string) acctView {
	w.t.Helper()
	got := w.read(loc)
	var v acctView
	if err := json.Unmarshal(got.Body, &v); err != nil {
		w.t.Fatalf("%s: GET %s body %q: %v", w.f.name, loc, got.Body, err)
	}
	return v
}

// roster is the members the account collection lists, failing unless the count agrees.
func (w *wrig) roster() []string {
	w.t.Helper()
	got := w.read(acctsPath)
	var c struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
		Count *int `json:"Members@odata.count"`
	}
	if err := json.Unmarshal(got.Body, &c); err != nil || c.Count == nil || *c.Count != len(c.Members) {
		w.t.Fatalf("%s: the account collection reads %q (%v), want members and their count", w.f.name, got.Body, err)
	}
	out := make([]string, len(c.Members))
	for i, m := range c.Members {
		out[i] = m.ID
	}
	return out
}

// names are the user names of the listed accounts, by member path.
func (w *wrig) names() map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for _, loc := range w.roster() {
		out[loc] = w.member(loc).UserName
	}
	return out
}

// memberOf is the listed member whose user name is user, or "".
func (w *wrig) memberOf(user string) string {
	w.t.Helper()
	for loc, name := range w.names() {
		if name == user {
			return loc
		}
	}
	return ""
}

func TestAccountCreate(t *testing.T) {
	t.Run("a created account logs in at once by Basic and by session, with the role it was given", func(t *testing.T) {
		for i, f := range families {
			w := acctRig(t, f, acctTree(acctMap, acctRoles, policies[i]))
			w.wantShutOut("before the create", "maker-h", "pw-h-02468")
			w.enrolled("maker-h", "pw-h-02468", "Operator")
			w.enrolled("reader-i", "pw-i-13579", "ReadOnly")
			w.wantLogsIn("the created Operator", "maker-h", "pw-h-02468")
			w.wantLogsIn("the created ReadOnly account", "reader-i", "pw-i-13579")
			made := w.sessionFor("maker-h", "pw-h-02468")
			var sess struct{ UserName string }
			if err := json.Unmarshal(made.Body, &sess); err != nil || sess.UserName != "maker-h" {
				t.Errorf("%s: the created account's session body %q, want its user", f.name, made.Body)
			}
			tok := bearing(valueOf(made, "X-Auth-Token"))
			if got := w.write("PATCH", typedSystem, `{"AssetTag":"x"}`, tok); isForm(got, f.rules.Forbidden) {
				t.Errorf("%s: the created Operator's PATCH by its session was forbidden", f.name)
			}
			w.wantForbidden("the created ReadOnly account's PATCH", w.write("PATCH", typedSystem, `{"AssetTag":"x"}`,
				basicRaw("reader-i:pw-i-13579")))
			// Last, as two failures lock an account in one family.
			w.wantShutOut("the created account with another's password", "maker-h", "pw-i-13579")
		}
	})
	t.Run("the member reads as the account, never its password, and the collection lists it", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			before := w.roster()
			got := w.enrol(admin, "maker-h", "pw-h-02468", "Operator")
			if strings.Contains(string(got.Body), "pw-h-02468") {
				t.Errorf("%s: the create's answer holds the password", f.name)
			}
			loc := valueOf(got, "Location")
			v := w.member(loc)
			if v.ODataID != loc || loc != acctsPath+"/"+v.ID || v.UserName != "maker-h" || v.RoleID != "Operator" ||
				v.Enabled == nil || !*v.Enabled || v.Locked == nil || *v.Locked || string(v.Password) != "null" ||
				v.Links.Role.ID != rolesPath+"Operator" || !strings.HasPrefix(v.Type, "#ManagerAccount.") {
				t.Errorf("%s: GET %s reads %+v, want the Operator maker-h, enabled, unlocked, no password", f.name, loc, v)
			}
			after := w.roster()
			if len(after) != len(before)+1 || !slices.Contains(after, loc) {
				t.Errorf("%s: the collection lists %q after the create, %q before; want the new member added", f.name,
					after, before)
			}
			for _, p := range append(after, acctsPath) {
				if strings.Contains(string(w.read(p).Body), "pw-h-02468") {
					t.Errorf("%s: GET %s holds the password", f.name, p)
				}
			}
		})
	})
	t.Run("the collection carries a tag that changes with its members", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		first := valueOf(w.read(acctsPath), "ETag")
		again := valueOf(w.read(acctsPath), "ETag")
		w.enrolled("maker-h", "pw-h-02468", "Operator")
		after := valueOf(w.read(acctsPath), "ETag")
		if first == "" || first != again || after == "" || after == first {
			t.Errorf("the collection's ETag reads %q, %q, then %q after a create; want one tag, then another", first,
				again, after)
		}
	})
	t.Run("a collection captured with no tag is served with none, before a create and after", func(t *testing.T) {
		tree := acctTree(acctMap, acctRoles, policyA)
		res := tree[acctsPath]
		res.Header = slices.DeleteFunc(slices.Clone(res.Header), func(h wire.Header) bool { return h.Name == "ETag" })
		tree[acctsPath] = res
		w := acctRig(t, families[0], tree)
		for i, step := range []string{"before a create", "after one"} {
			if i > 0 {
				w.enrolled("maker-h", "pw-h-02468", "Operator")
			}
			if got := w.read(acctsPath); got.Status != 200 || len(values(got, "ETag")) != 0 {
				t.Errorf("%s: %d with tags %q, want the collection untagged as captured", step, got.Status, values(got, "ETag"))
			}
		}
	})
	t.Run("the collection repeats its tag in its body where the captured one does, and only there", func(t *testing.T) {
		tree := acctTree(acctMap, acctRoles, policyA)
		bare := acctRig(t, families[0], tree)
		if _, ok := valueAt(t, bare.read(acctsPath), "/@odata.etag"); ok {
			t.Errorf("the collection repeats a tag its capture does not")
		}
		res := tree[acctsPath]
		res.Body = []byte(strings.Replace(string(res.Body), "{", `{"@odata.etag":"\"c1\"",`, 1))
		tree[acctsPath] = res
		w := acctRig(t, families[0], tree)
		var tags []string
		for i, step := range []string{"before a create", "after one"} {
			if i > 0 {
				w.enrolled("maker-h", "pw-h-02468", "Operator")
			}
			got := w.read(acctsPath)
			body, ok := valueAt(t, got, "/@odata.etag")
			tag := valueOf(got, "ETag")
			if quoted, _ := json.Marshal(tag); !ok || body != string(quoted) || tag == "" || tag == `"c1"` {
				t.Errorf("%s: the body's tag reads %s (%v), the head's %q; want the head's own", step, body, ok, tag)
			}
			tags = append(tags, tag)
		}
		if tags[0] == tags[1] {
			t.Errorf("the tag %q did not change with the members", tags[0])
		}
		f := families[0]
		rule := func(string) profile.ETag { return profile.ETag{Digits: 10, Upper: true} }
		ruled := writeRigOn(t, f, tree, controller.WithBinding(controller.Binding{ETag: rule}),
			controller.WithSessions(sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)))
		got := ruled.read(acctsPath)
		body, _ := valueAt(t, got, "/@odata.etag")
		if tag := valueOf(got, "ETag"); !regexp.MustCompile(`^"[0-9A-F]{10}"$`).MatchString(tag) || body != strconv.Quote(tag) {
			t.Errorf("under a rule of 10 upper-case digits, the head's tag %q and the body's %s", tag, body)
		}
	})
	t.Run("a stated form repeats the tag in the listing even where the capture holds no collection", func(t *testing.T) {
		f := families[0]
		tree := acctTree(acctMap, acctRoles, policyA)
		delete(tree, acctsPath)
		for _, c := range []struct {
			rule   profile.ETag
			inBody bool
		}{{profile.ETag{Digits: 10, InBody: profile.AsHeader}, true}, {profile.ETag{Digits: 10}, false}} {
			rule := func(string) profile.ETag { return c.rule }
			w := writeRigOn(t, f, tree, controller.WithBinding(controller.Binding{ETag: rule}),
				controller.WithSessions(sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)))
			got := w.read(acctsPath)
			body, ok := valueAt(t, got, "/@odata.etag")
			tag := valueOf(got, "ETag")
			if quoted, _ := json.Marshal(tag); got.Status != 200 || tag == "" || ok != c.inBody || ok && body != string(quoted) {
				t.Errorf("%+v: %d, the head's tag %q, the body's %s (%v); want the body to repeat it: %v", c.rule, got.Status,
					tag, body, ok, c.inBody)
			}
		}
	})
	t.Run("a stated form repeats a kept tag in the head's form, and with none stated the body keeps its own", func(t *testing.T) {
		f := families[0]
		tree := acctTree(acctMap, acctRoles, policyA)
		res := tree[acctsPath]
		res.Body = []byte(strings.Replace(string(res.Body), "{", `{"@odata.etag":"c1",`, 1))
		res.Header = slices.Clone(res.Header)
		res.Header[slices.IndexFunc(res.Header, func(h wire.Header) bool { return h.Name == "ETag" })].Value = `"c1"`
		tree[acctsPath] = res
		for _, c := range []struct {
			rule profile.ETag
			want string
		}{{profile.ETag{Kept: true, InBody: profile.AsHeader}, `"\"c1\""`}, {profile.ETag{Kept: true}, `"c1"`}} {
			rule := func(string) profile.ETag { return c.rule }
			w := writeRigOn(t, f, tree, controller.WithBinding(controller.Binding{ETag: rule}),
				controller.WithSessions(sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)))
			got := w.read(acctsPath)
			if body, _ := valueAt(t, got, "/@odata.etag"); valueOf(got, "ETag") != `"c1"` || body != c.want {
				t.Errorf("%+v: the head's tag %q, the body's %s; want the head's kept and the body's %s", c.rule,
					valueOf(got, "ETag"), body, c.want)
			}
		}
	})
	t.Run("the listing's tag is drawn under the seed of the controller's life where the rule is seeded", func(t *testing.T) {
		f := families[0]
		tree := acctTree(acctMap, acctRoles, policyA)
		read := func(seed string) (first, rebooted string) {
			w := writeRigOn(t, f, tree, controller.WithBinding(controller.Binding{ETag: func(string) profile.ETag {
				return profile.ETag{Digits: 10, Seeded: true}
			}}), controller.WithTagSeed([]byte(seed)),
				controller.WithSessions(sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)))
			first = valueOf(w.read(acctsPath), "ETag")
			w.sim.Reset()
			w.after(bootPause)
			return first, valueOf(w.read(acctsPath), "ETag")
		}
		a, ar := read("seed-a")
		again, againr := read("seed-a")
		b, _ := read("seed-b")
		if !regexp.MustCompile(`^"[0-9a-f]{10}"$`).MatchString(a) || a != again || a == b || ar == a || ar != againr {
			t.Errorf("seed a: %s, rebooted %s, then %s, %s; seed b: %s; want 10 digits, one tag per seed and life", a, ar,
				again, againr, b)
		}
	})
	t.Run("configured accounts are listed beside created ones and cannot be deleted", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			loc := w.enrolled("maker-h", "pw-h-02468", "Operator")
			byName := map[string]string{}
			for l, name := range w.names() {
				byName[name] = l
			}
			for _, a := range configured {
				if byName[a.UserName] == "" {
					t.Errorf("%s: the collection does not list the configured %s", f.name, a.UserName)
				}
			}
			if byName["maker-h"] != loc || len(byName) != len(configured)+1 {
				t.Errorf("%s: the collection lists %v, want the configured accounts and maker-h at %s", f.name, byName, loc)
			}
			got := w.write("DELETE", byName[admin2.UserName], "")
			if got.Status != http.StatusMethodNotAllowed || !strings.Contains(string(got.Body), "ResourceCannotBeDeleted") {
				t.Errorf("%s: DELETE of a configured account = %d %q, want 405 ResourceCannotBeDeleted", f.name, got.Status,
					got.Body)
			}
			w.wantLogsIn("the configured account after its DELETE", admin2.UserName, admin2.Password)
			w.wantPropRefusal("a create under a configured account's name", w.enrol(admin, admin2.UserName, "pw-new-0123",
				"ReadOnly"), f.forms.Exists, "UserName")
			w.wantLogsIn("the configured account after a create under its name", admin2.UserName, admin2.Password)
			if got := w.sessionFor(admin2.UserName, "pw-new-0123"); got.Status == http.StatusCreated {
				t.Errorf("%s: the refused create's password logs in as the configured account", f.name)
			}
		})
	})
	t.Run("accounts the capture lists are not served", func(t *testing.T) {
		ids := []string{"77", "abc"}
		tree := acctTree(acctMap, acctRoles, policyA)
		tree[acctsPath] = allowing("GET, POST", `{"@odata.id":"`+acctsPath+`","Members":[{"@odata.id":"`+acctsPath+
			`/77"},{"@odata.id":"`+acctsPath+`/abc"}],"Members@odata.count":2}`)
		for _, id := range ids {
			tree[acctsPath+"/"+id] = allowing("GET, PATCH, DELETE", `{"@odata.type":"#ManagerAccount.v1_14_2.ManagerAccount",`+
				`"@odata.id":"`+acctsPath+"/"+id+`","Id":"`+id+`","UserName":"SYNTHUSER`+id+`","RoleId":"Administrator"}`)
		}
		w := acctRig(t, families[0], tree)
		loc := w.enrolled("maker-h", "pw-h-02468", "Operator")
		names := w.names()
		if len(names) != len(configured)+1 || names[loc] != "maker-h" {
			t.Errorf("the collection lists %v, want only the configured accounts and maker-h", names)
		}
		for _, id := range ids {
			p := acctsPath + "/" + id
			if names[p] != "" {
				t.Fatalf("an account took the captured id %s", id)
			}
			wantStatus(t, w.do("GET", p, "", basicFor(admin)), http.StatusNotFound, "GET of the captured member %s", p)
			wantStatus(t, w.write("DELETE", p, ""), http.StatusNotFound, "DELETE of the captured member %s", p)
			wantStatus(t, w.write("PATCH", p, `{"Password":"pw-x-01234"}`), http.StatusNotFound,
				"PATCH of the captured member %s", p)
		}
		w.wantShutOut("a captured account's name", "SYNTHUSER77", "anything-1")
	})
	t.Run("a member's path is never given to another account after a delete", func(t *testing.T) {
		w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
		gone := w.enrolled("maker-h", "pw-h-0246", "Operator")
		w.wantDone("the delete", w.write("DELETE", gone, ""))
		var made []string
		for n := range 3 {
			made = append(made, w.enrolled(fmt.Sprintf("next-%d", n), "pw-next-01", "ReadOnly"))
		}
		if slices.Contains(made, gone) {
			t.Errorf("a create after the delete was given the deleted member's path %s: %q", gone, made)
		}
		wantStatus(t, w.do("GET", gone, "", basicFor(admin)), http.StatusNotFound, "GET of the deleted member")
	})
	t.Run("an account disabled at its create exists but does not log in", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			got := w.write("POST", acctsPath, `{"UserName":"idle-j","Password":"pw-j-97531","RoleId":"Operator",`+
				`"Enabled":false}`)
			if got.Status != http.StatusCreated {
				t.Fatalf("%s: a disabled create = %d %q, want 201", f.name, got.Status, got.Body)
			}
			if v := w.member(valueOf(got, "Location")); v.Enabled == nil || *v.Enabled {
				t.Errorf("%s: the disabled account reads Enabled %v", f.name, v.Enabled)
			}
			w.wantShutOut("the disabled account", "idle-j", "pw-j-97531")
			got = w.write("POST", acctsPath, `{"UserName":"busy-k","Password":"pw-k-97531","RoleId":"Operator"}`)
			if got.Status != http.StatusCreated {
				t.Fatalf("%s: a create naming no Enabled = %d %q, want 201", f.name, got.Status, got.Body)
			}
			w.wantLogsIn("an account created with no Enabled", "busy-k", "pw-k-97531")
		})
	})
	t.Run("annotations in a create are ignored", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		got := w.write("POST", acctsPath, `{"@odata.type":"#ManagerAccount.v1_14_2.ManagerAccount","UserName":"maker-h",`+
			`"Password":"pw-h-02468","Password@Redfish.AllowableValues":[],"RoleId":"Operator"}`)
		if got.Status != http.StatusCreated {
			t.Fatalf("a create with annotations = %d %q, want 201", got.Status, got.Body)
		}
		w.wantLogsIn("the account created with annotations", "maker-h", "pw-h-02468")
		w.wantUnmodelled("a create with annotations")
	})
	t.Run("a controller that does not model writes refuses a create, as a replay does", func(t *testing.T) {
		r := rigged(t, rulesA, acctTree(acctMap, acctRoles, policyA), "seed-replay-accounts")
		got := r.do("POST", acctsPath, newAcct("maker-h", "pw-h-02468", "Operator"), basicFor(admin))
		if got.Status != http.StatusMethodNotAllowed {
			t.Errorf("a create on a replay = %d %q, want 405", got.Status, got.Body)
		}
		if got := r.do("POST", sessionsPath, loginOf("maker-h", "pw-h-02468")); got.Status == http.StatusCreated {
			t.Error("the account refused on a replay logs in")
		}
	})
}

func TestAccountDelete(t *testing.T) {
	t.Run("a delete ends the account's sessions and its Basic logins, and no one else's", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			loc := w.enrolled("leaver-l", "pw-l-86420", "Operator")
			made := w.sessionFor("leaver-l", "pw-l-86420")
			tok, at := valueOf(made, "X-Auth-Token"), valueOf(made, "Location")
			kept, keptAt := w.login(admin2)
			w.wantReads(f.name+": the account's session before the delete", tok)
			w.wantDone("the delete", w.write("DELETE", loc, ""))
			w.wantForm(f.name+": a read with the deleted account's token", w.do("GET", systemsPath, "", bearing(tok)),
				f.rules.Unauthorized)
			w.wantShutOut("the deleted account", "leaver-l", "pw-l-86420")
			w.wantReads(f.name+": another account's session", kept)
			members, _ := w.listed(bearing(kept))
			if slices.Contains(members, at) || !slices.Contains(members, keptAt) {
				t.Errorf("%s: after the delete the sessions listed are %q, want %s gone and %s kept", f.name, members, at,
					keptAt)
			}
			if got := w.do("GET", loc, "", basicFor(admin)); got.Status != http.StatusNotFound {
				t.Errorf("%s: GET of the deleted member = %d, want 404", f.name, got.Status)
			}
			if slices.Contains(w.roster(), loc) {
				t.Errorf("%s: the collection still lists the deleted member", f.name)
			}
			if got := w.write("DELETE", loc, ""); got.Status != http.StatusNotFound {
				t.Errorf("%s: a second DELETE = %d, want 404", f.name, got.Status)
			}
			w.wantUnmodelled("deletes")
		})
	})
	t.Run("an account may not delete itself, and goes on", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			self := controller.Account{UserName: "self-m", Password: "pw-m-11223", RoleID: "Administrator"}
			loc := w.enrolled(self.UserName, self.Password, self.RoleID)
			tok, _ := w.login(self)
			w.wantForbidden("the DELETE of itself by its session", w.write("DELETE", loc, "", bearing(tok)))
			w.wantForbidden("the DELETE of itself by Basic", w.write("DELETE", loc, "", basicFor(self)))
			if !slices.Contains(w.roster(), loc) {
				t.Errorf("%s: the account is gone", f.name)
			}
			w.wantReads(f.name+": its session", tok)
			w.wantLogsIn("the account after its DELETEs", self.UserName, self.Password)
		})
	})
	t.Run("where the family lets an account delete itself, it does, and its sessions end as for any deleted account",
		func(t *testing.T) {
			for i, f := range families {
				f.rules.DeleteOwnAccount = true
				w := acctRig(t, f, acctTree(acctMap, acctRoles, policies[i]))
				self := controller.Account{UserName: "self-m", Password: "pw-m-11223", RoleID: "Administrator"}
				loc := w.enrolled(self.UserName, self.Password, self.RoleID)
				tok, at := w.login(self)
				other, otherAt := w.login(self)
				kept, keptAt := w.login(admin2)
				w.wantDone("the DELETE of itself by its session", w.write("DELETE", loc, "", bearing(tok)))
				w.wantForm(f.name+": its own token after it", w.do("GET", systemsPath, "", bearing(tok)), f.rules.Unauthorized)
				w.wantForm(f.name+": its other session", w.do("GET", systemsPath, "", bearing(other)), f.rules.Unauthorized)
				w.wantReads(f.name+": another account's session", kept)
				members, _ := w.listed(bearing(kept))
				if slices.Contains(members, at) || slices.Contains(members, otherAt) || !slices.Contains(members, keptAt) {
					t.Errorf("%s: after the delete the sessions listed are %q, want %s and %s gone and %s kept", f.name, members,
						at, otherAt, keptAt)
				}
				if slices.Contains(w.roster(), loc) {
					t.Errorf("%s: the collection still lists the account that deleted itself", f.name)
				}
				if got := w.do("GET", loc, "", basicFor(admin)); got.Status != http.StatusNotFound {
					t.Errorf("%s: GET of the deleted member = %d, want 404", f.name, got.Status)
				}
				w.wantShutOut("the account that deleted itself", self.UserName, self.Password)
			}
		})
	t.Run("where the family lets an account delete itself, a Basic DELETE of itself does, and it logs in no more",
		func(t *testing.T) {
			for i, f := range families {
				f.rules.DeleteOwnAccount = true
				w := acctRig(t, f, acctTree(acctMap, acctRoles, policies[i]))
				self := controller.Account{UserName: "self-b", Password: "pw-b-33445", RoleID: "Administrator"}
				loc := w.enrolled(self.UserName, self.Password, self.RoleID)
				w.wantDone("the DELETE of itself by Basic", w.write("DELETE", loc, "", basicFor(self)))
				if slices.Contains(w.roster(), loc) {
					t.Errorf("%s: the collection still lists the account that deleted itself", f.name)
				}
				w.wantShutOut("the account that deleted itself by Basic", self.UserName, self.Password)
			}
		})
	t.Run("a configured account still answers 405 to its own DELETE where the family lets accounts delete themselves",
		func(t *testing.T) {
			for i, f := range families {
				f.rules.DeleteOwnAccount = true
				w := acctRig(t, f, acctTree(acctMap, acctRoles, policies[i]))
				var loc string
				for l, name := range w.names() {
					if name == admin2.UserName {
						loc = l
					}
				}
				tok, _ := w.login(admin2)
				got := w.write("DELETE", loc, "", bearing(tok))
				if got.Status != http.StatusMethodNotAllowed || !strings.Contains(string(got.Body), "ResourceCannotBeDeleted") {
					t.Errorf("%s: DELETE of a configured account by itself = %d %q, want 405 ResourceCannotBeDeleted", f.name,
						got.Status, got.Body)
				}
				w.wantReads(f.name+": the configured account's session", tok)
			}
		})
}

func TestAccountPrivileges(t *testing.T) {
	t.Run("who may create and delete is the captured map's ConfigureUsers", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			for _, who := range []controller.Account{operator, viewer, roleless, auditor} {
				name := "by-" + who.UserName
				w.wantForbidden(who.UserName+"'s create", w.enrol(who, name, "pw-by-01234", "ReadOnly"))
				w.wantShutOut(who.UserName+"'s refused account", name, "pw-by-01234")
			}
			wantStatus(t, w.enrol(keeper, "kept-n", "pw-n-01234", "ReadOnly"), http.StatusCreated,
				"%s: a create by a role holding ConfigureUsers alone", f.name)
			loc := w.enrolled("target-o", "pw-o-01234", "ReadOnly")
			for _, who := range []controller.Account{operator, viewer, roleless, auditor} {
				w.wantForbidden(who.UserName+"'s delete", w.write("DELETE", loc, "", basicFor(who)))
			}
			w.wantLogsIn("the account others may not delete", "target-o", "pw-o-01234")
			w.wantDone("a delete by a role holding ConfigureUsers alone", w.write("DELETE", loc, "", basicFor(keeper)))
			w.wantShutOut("the account the keeper deleted", "target-o", "pw-o-01234")
		})
	})
	t.Run("the role check comes before anything the body says", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			w.wantForbidden("a ReadOnly create with a short password", w.enrol(viewer, "short-p", "x", "ReadOnly"))
			w.wantForbidden("a ReadOnly create under a configured name", w.enrol(viewer, admin2.UserName, "pw-q-01234",
				"ReadOnly"))
			w.wantForbidden("a ReadOnly create with an unknown role", w.enrol(viewer, "short-p", "pw-q-01234", "Nobody"))
			w.wantForbidden("a ReadOnly create with no body", w.writeAs("POST", acctsPath, nil, nil, basicFor(viewer)))
			w.wantPropRefusal("UserAdmin's create with a short password, past the role check", w.enrol(keeper, "short-p",
				"x", "ReadOnly"), f.forms.Format, "Password")
			w.sim.Lockdown(true)
			w.wantForbidden("a ReadOnly create in lockdown", w.enrol(viewer, "short-p", "pw-q-01234", "ReadOnly"))
		})
	})
	t.Run("no account raises its own role or makes one above its own", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			low := w.enrolled("low-r", "pw-r-01234", "ReadOnly")
			mid := w.enrolled("mid-s", "pw-s-01234", "Operator")
			self := basicRaw("low-r:pw-r-01234")
			w.wantForbidden("a ReadOnly account's PATCH of its own role", w.write("PATCH", low,
				`{"RoleId":"Administrator"}`, self))
			w.wantForbidden("a ReadOnly account's PATCH of another's role", w.write("PATCH", mid,
				`{"RoleId":"ReadOnly"}`, self))
			w.wantForbidden("an Operator's PATCH of its own role", w.write("PATCH", mid, `{"RoleId":"Administrator"}`,
				basicRaw("mid-s:pw-s-01234")))
			if v := w.member(low); v.RoleID != "ReadOnly" {
				t.Errorf("%s: after the refused PATCH the account's role reads %s", f.name, v.RoleID)
			}
			w.wantForbidden("the ReadOnly account's write after it", w.write("PATCH", typedSystem, `{"AssetTag":"x"}`, self))
			for _, role := range []string{"Administrator", "Operator"} {
				name := "up-" + strings.ToLower(role)
				w.wantForbidden("a create by UserAdmin of an "+role, w.enrol(keeper, name, "pw-up-01234", role))
				w.wantShutOut("UserAdmin's refused "+role, name, "pw-up-01234")
			}
			for _, role := range []string{"ReadOnly", "UserAdmin"} {
				if got := w.enrol(keeper, "even-"+strings.ToLower(role), "pw-ev-01234", role); got.Status !=
					http.StatusCreated {
					t.Errorf("%s: a create by UserAdmin of a %s = %d %q, want 201", f.name, role, got.Status, got.Body)
				}
			}
		})
	})
	t.Run("ConfigureSelf alone lets an account change its own password, and nothing of another's", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			low := w.enrolled("self-r", "pw-r-01234", "ReadOnly")
			other := w.enrolled("other-s", "pw-s-01234", "ReadOnly")
			self := basicRaw("self-r:pw-r-01234")
			w.wantDone("a ReadOnly account's change of its own password", w.write("PATCH", low,
				`{"Password":"pw-r-56789"}`, self))
			// Once only, as two failures lock an account in one family.
			if got := w.sessionFor("self-r", "pw-r-01234"); !isForm(got, f.rules.LoginRefused) {
				t.Errorf("%s: its old password = %d %q, want the login-refused form", f.name, got.Status, got.Body)
			}
			w.wantLogsIn("its new password", "self-r", "pw-r-56789")
			self = basicRaw("self-r:pw-r-56789")
			short := strings.Repeat("q", p["MinPasswordLength"].(int)-1)
			got := w.write("PATCH", low, `{"Password":"`+short+`"}`, self)
			w.wantPropRefusal("its change to a password under the policy", got, f.forms.Format, "Password")
			if strings.Contains(string(got.Body), short) {
				t.Errorf("%s: the refused change echoes the password", f.name)
			}
			w.wantLogsIn("the password kept after a refused change", "self-r", "pw-r-56789")
			got = w.write("PATCH", low, `{"Password":{"":"pw-r-13579"}}`, self)
			w.wantPropRefusal("its change through a member with no name", got, f.forms.TypeError, "Password")
			w.wantLogsIn("the password kept after it", "self-r", "pw-r-56789")
			w.wantForbidden("its change of another's password", w.write("PATCH", other, `{"Password":"pw-s-56789"}`, self))
			w.wantLogsIn("the other account's password", "other-s", "pw-s-01234")
			w.wantForbidden("its change of another's role", w.write("PATCH", other, `{"RoleId":"ReadOnly"}`, self))
			w.wantForbidden("its change of its own role with its password", w.write("PATCH", low,
				`{"Password":"pw-r-24680","RoleId":"Administrator"}`, self))
			w.wantLogsIn("the password kept after the refused role change", "self-r", "pw-r-56789")
			w.wantForbidden("an Operator's change of another's password", w.write("PATCH", other,
				`{"Password":"pw-s-56789"}`, basicFor(operator)))
			w.wantDone("an Administrator's change of another's password", w.write("PATCH", other,
				`{"Password":"pw-s-97531"}`))
			w.wantLogsIn("the password the Administrator set", "other-s", "pw-s-97531")
			w.wantUnmodelled("password changes")
			if held := fmt.Sprintf("%+v %+v", w.sim.Log(), w.sim.Unmodelled()); strings.Contains(held, "pw-") {
				t.Errorf("%s: the request log or the unmodelled list holds a password", f.name)
			}
			got = w.write("PATCH", other, `{"RoleId":"Operator"}`)
			w.wantPropRefusal("an Administrator's change of a role", got, f.forms.NotWritable, "RoleId")
			w.wantUnmodelled("a role change",
				controller.UnmodelledWrite{Method: "PATCH", Path: other, Property: "RoleId", Count: 1})
			if v := w.member(other); v.RoleID != "ReadOnly" {
				t.Errorf("%s: after the refused role change the account's role reads %s", f.name, v.RoleID)
			}
			w.wantLogsIn("the password kept after the refused role change", "other-s", "pw-s-97531")
		})
	})
	t.Run("ConfigureSelf grants the own account only, wherever it stands in a set", func(t *testing.T) {
		withPatch := func(sets ...privSet) []mapping {
			out := slices.Clone(acctMap)
			out[len(out)-1] = mapping{Entity: "ManagerAccount", OperationMap: map[string][]privSet{
				"GET": needs("Login"), "PATCH": sets, "DELETE": needs("ConfigureUsers")}}
			return out
		}
		for name, c := range map[string]struct {
			maps          []mapping
			operatorOther bool
		}{
			"Login and ConfigureSelf": {withPatch(privSet{Privilege: []string{"Login", "ConfigureSelf"}}), false},
			"ConfigureComponents, or Login and ConfigureSelf": {withPatch(privSet{Privilege: []string{"ConfigureComponents"}},
				privSet{Privilege: []string{"Login", "ConfigureSelf"}}), true},
		} {
			w := acctRig(t, families[0], acctTree(c.maps, acctRoles, policyA))
			low := w.enrolled("self-r", "pw-r-01234", "ReadOnly")
			other := w.enrolled("other-s", "pw-s-01234", "ReadOnly")
			self := basicRaw("self-r:pw-r-01234")
			w.wantDone(name+": a ReadOnly account's change of its own password", w.write("PATCH", low,
				`{"Password":"pw-r-56789"}`, self))
			self = basicRaw("self-r:pw-r-56789")
			w.wantForbidden(name+": a ReadOnly account's change of another's password", w.write("PATCH", other,
				`{"Password":"pw-s-56789"}`, self))
			w.wantForbidden(name+": a ReadOnly account's change of its own role", w.write("PATCH", low,
				`{"RoleId":"Administrator"}`, self))
			got := w.write("PATCH", other, `{"Password":"pw-s-24680"}`, basicFor(operator))
			if c.operatorOther {
				w.wantDone(name+": an Operator's change of another's password by its own grant", got)
			} else {
				w.wantForbidden(name+": an Operator's change of another's password", got)
			}
			w.wantForbidden(name+": an Operator's change of another's role", w.write("PATCH", other,
				`{"RoleId":"Administrator"}`, basicFor(operator)))
		}
	})
	t.Run("an account the controller does not hold is not one's own, whatever the set beside ConfigureSelf", func(t *testing.T) {
		maps := slices.DeleteFunc(slices.Clone(splitMap), func(m mapping) bool { return m.Entity == "ManagerAccount" })
		maps = append(maps, mapping{Entity: "ManagerAccount", OperationMap: map[string][]privSet{
			"PATCH": {{Privilege: []string{"Login", "ConfigureSelf"}}}}})
		for _, f := range families {
			w := writeRigOn(t, f, privilegeTree(maps, capturedRoles))
			w.wantForbidden("a ReadOnly PATCH of another account", w.write("PATCH", otherAccount, `{"Password":"x"}`,
				basicFor(viewer)))
			if got := w.write("PATCH", otherAccount, `{"Password":"x"}`); isForm(got, f.rules.Forbidden) {
				t.Errorf("%s: an Administrator's PATCH of another account was forbidden", f.name)
			}
		}
	})
	t.Run("with a map that grants an account's PATCH to no one, no account changes even its own password", func(t *testing.T) {
		closed := slices.Clone(acctMap)
		closed[len(closed)-1] = mapping{Entity: "ManagerAccount", OperationMap: map[string][]privSet{
			"GET": needs("Login"), "PATCH": needs("ConfigureUsers"), "DELETE": needs("ConfigureUsers")}}
		w := acctRig(t, families[0], acctTree(closed, acctRoles, policyA))
		low := w.enrolled("self-r", "pw-r-01234", "ReadOnly")
		w.wantForbidden("a ReadOnly account's change of its own password", w.write("PATCH", low,
			`{"Password":"pw-r-56789"}`, basicRaw("self-r:pw-r-01234")))
		w.wantLogsIn("the password kept", "self-r", "pw-r-01234")
	})
	t.Run("a role is one the controller holds, by its exact name", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			for n, role := range []string{"Nobody", "", "readonly", "ReadOnly ", "Administrator/x", "../Administrator",
				"x/../Administrator", "%2e%2e/Administrator", "Administrator%2F", "Administrator?x", "Administrator#x",
				"Administrator\u0000", "\u202eAdministrator"} {
				name := fmt.Sprintf("role-%d", n)
				w.wantPropRefusal(fmt.Sprintf("a create with role %q", role), w.enrol(admin, name, "pw-t-01234", role),
					f.forms.NotInList, "RoleId")
				w.wantShutOut(fmt.Sprintf("the account refused role %q", role), name, "pw-t-01234")
			}
			w.enrolled("audit-u", "pw-u-01234", "Auditor")
			w.wantLogsIn("an account with a captured role the family does not know", "audit-u", "pw-u-01234")
		})
		tree := acctTree(acctMap, acctRoles, policyA)
		hostile := []string{"../Administrator", "Administrator/x", "%2e%2e/Administrator", "x/../Administrator"}
		for _, role := range hostile {
			tree[rolesPath+role] = tree[rolesPath+"Administrator"]
		}
		w := acctRig(t, families[0], tree)
		for n, role := range hostile {
			w.wantPropRefusal(fmt.Sprintf("a role %q whose joined path the capture holds", role),
				w.enrol(admin, fmt.Sprintf("path-%d", n), "pw-t-01234", role), formsA.NotInList, "RoleId")
		}
		w = acctRig(t, families[0], acctTree(acctMap, nil, policyA))
		w.wantPropRefusal("a role neither captured nor predefined", w.enrol(admin, "audit-u", "pw-u-01234", "Auditor"),
			formsA.NotInList, "RoleId")
		w.enrolled("plain-v", "pw-v-01234", "ReadOnly")
	})
}

func TestAccountPasswordPolicy(t *testing.T) {
	t.Run("the captured length bounds hold, counted in characters", func(t *testing.T) {
		for i, f := range families {
			p := policies[i]
			lo, hi := p["MinPasswordLength"].(int), p["MaxPasswordLength"].(int)
			w := acctRig(t, f, acctTree(acctMap, acctRoles, p))
			cases := []struct {
				password string
				ok       bool
			}{
				{strings.Repeat("q", lo-1), false},
				{strings.Repeat("q", lo), true},
				{strings.Repeat("q", hi), true},
				{strings.Repeat("q", hi+1), false},
				{strings.Repeat("\u00e9", lo-1), false},
				{strings.Repeat("\u00e9", hi), true},
				{strings.Repeat("\U0001f511", hi), true},
				{strings.Repeat("\U0001f511", hi+1), false},
			}
			for n, c := range cases {
				name := fmt.Sprintf("len-%d", n)
				got := w.enrol(admin, name, c.password, "ReadOnly")
				what := fmt.Sprintf("a password of %d characters, %d bytes", len([]rune(c.password)), len(c.password))
				if c.ok {
					if got.Status != http.StatusCreated {
						t.Errorf("%s: %s = %d %q, want 201", f.name, what, got.Status, got.Body)
					}
					w.wantLogsIn(what, name, c.password)
					continue
				}
				w.wantPropRefusal(what, got, f.forms.Format, "Password")
				if strings.Contains(string(got.Body), c.password) {
					t.Errorf("%s: the refusal of %s echoes it", f.name, what)
				}
				w.wantShutOut("the account refused "+what, name, c.password)
				if again := w.enrol(admin, name, strings.Repeat("q", lo), "ReadOnly"); again.Status != http.StatusCreated {
					t.Errorf("%s: the name refused for %s, created again = %d %q, want 201", f.name, what, again.Status,
						again.Body)
				}
			}
			w.wantUnmodelled("policy refusals")
		}
	})
	t.Run("a bound not captured, or captured unusable, is not held, though a login's own bound is", func(t *testing.T) {
		long := strings.Repeat("w", 1024)
		cases := []struct {
			what   string
			p      policy
			accept []string
			refuse []string
		}{
			{"no minimum", policyA.with("MinPasswordLength", nil), []string{"a", "abcdefg"}, nil},
			{"no maximum", policyA.with("MaxPasswordLength", nil), []string{strings.Repeat("w", 21), long},
				[]string{long + "w", "short"}},
			{"a minimum that is not a number", policyA.with("MinPasswordLength", "8"), []string{"a"}, nil},
			{"a negative minimum", policyA.with("MinPasswordLength", -1), []string{"a"}, nil},
			{"a fractional maximum", policyA.with("MaxPasswordLength", 20.5), []string{strings.Repeat("w", 30)},
				[]string{"short"}},
			{"a negative maximum", policyA.with("MaxPasswordLength", -1), []string{strings.Repeat("w", 30)},
				[]string{"short"}},
			{"a minimum above the maximum", policyA.with("MinPasswordLength", 20, "MaxPasswordLength", 8),
				[]string{"a", strings.Repeat("w", 30)}, nil},
		}
		for _, c := range cases {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, c.p))
			for n, pw := range c.accept {
				name := fmt.Sprintf("ok-%d", n)
				if got := w.enrol(admin, name, pw, "ReadOnly"); got.Status != http.StatusCreated {
					t.Errorf("%s: a password of %d bytes = %d %q, want 201", c.what, len(pw), got.Status, got.Body)
					continue
				}
				w.wantLogsIn(fmt.Sprintf("%s: a password of %d bytes", c.what, len(pw)), name, pw)
			}
			for n, pw := range c.refuse {
				w.wantPropRefusal(fmt.Sprintf("%s: a password of %d bytes", c.what, len(pw)),
					w.enrol(admin, fmt.Sprintf("no-%d", n), pw, "ReadOnly"), formsA.Format, "Password")
			}
		}
	})
}

// hand is a create's write as a view that let bytes through would hand it over: the values raw, unchecked.
func hand(name, password string) *controller.Write {
	return &controller.Write{Props: []controller.Property{{Pointer: "/UserName", Value: json.RawMessage(name)},
		{Pointer: "/Password", Value: json.RawMessage(password)}, {Pointer: "/RoleId", Value: json.RawMessage(`"ReadOnly"`)}}}
}

func TestAccountFieldsAreHostile(t *testing.T) {
	t.Run("a name a login could not present, or a reader could be misled by, is refused", func(t *testing.T) {
		// One name per rule: a C0, DEL or C1 control, an empty or overlong name, a colon, the replacement
		// character, each class of invisible or format character, and space or a mark at either end.
		names := map[string]string{
			"empty": "", "a NUL": "nu\u0000l", "a DEL": "de\u007fl", "a C1 CSI": "cs\u009bi", "a colon": "co:lon",
			"the replacement character": "re\ufffdpl", "one byte past a login's bound": strings.Repeat("n", 1025),
			"a right-to-left override": "adm\u202eni", "a line separator": "ad\u2028min",
			"a paragraph separator": "ad\u2029min", "a blank Braille pattern": "ad\u2800min",
			"a private-use character": "ad\ue000min", "a variation selector": "ad\ufe0fmin",
			"a Hangul filler": "han\u3164", "a noncharacter": "ad\ufdd0min",
			"a leading ideographic space": "\u3000lead", "a trailing no-break space": "trail\u00a0",
			"a leading combining mark":                           "\u0301ad",
			"a configured name with a zero-width space after it": admin.UserName + "\u200b",
		}
		forAccounts(t, func(f family, w *wrig, p policy) {
			before := w.roster()
			for what, name := range names {
				got := w.enrol(admin, name, "pw-x-01234", "ReadOnly")
				w.wantPropRefusal("a name holding "+what, got, f.forms.Format, "UserName")
				if escaped, _ := json.Marshal(name); name != "" && (strings.Contains(string(got.Body), name) ||
					strings.Contains(string(got.Body), string(escaped[1:len(escaped)-1]))) {
					t.Errorf("%s: the refusal of a name holding %s echoes it", f.name, what)
				}
			}
			if after := w.roster(); !slices.Equal(after, before) {
				t.Errorf("%s: refused names changed the collection from %q to %q", f.name, before, after)
			}
			w.wantUnmodelled("refused names")
		})
	})
	t.Run("a name within the rules is created and logs in both ways", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			for _, name := range []string{"a.b-c_d@e", "zo\u00eb", "\u7528\u6237", "two words", "x", "e\u0301t\u0301e",
				"\u0430dmin-a",
				strings.Repeat("n", 1024)} {
				w.enrolled(name, "pw-y-01234", "ReadOnly")
				w.wantLogsIn(fmt.Sprintf("the name %.20q", name), name, "pw-y-01234")
				if loc := w.memberOf(name); loc == "" {
					t.Errorf("%s: the collection does not list %.20q", f.name, name)
				}
			}
		})
	})
	t.Run("a name held already, in any case, is refused", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			w.enrolled("maker-h", "pw-h-02468", "Operator")
			for _, name := range []string{"maker-h", "Maker-H", "MAKER-H", admin.UserName, strings.ToUpper(viewer.UserName)} {
				w.wantPropRefusal("a create of "+name, w.enrol(admin, name, "pw-z-01234", "ReadOnly"), f.forms.Exists,
					"UserName")
				if got := w.sessionFor(name, "pw-z-01234"); got.Status == http.StatusCreated {
					t.Errorf("%s: the refused duplicate %s logs in with its password", f.name, name)
				}
			}
			w.wantLogsIn("the first maker-h", "maker-h", "pw-h-02468")
			if got := len(w.roster()); got != len(configured)+1 {
				t.Errorf("%s: the collection lists %d accounts, want %d", f.name, got, len(configured)+1)
			}
		})
	})
	t.Run("a password a login could not present is refused; one that only looks odd is held", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			for what, pw := range map[string]string{"a NUL": "pw\u0000-01234", "a newline": "pw\n-01234",
				"a DEL": "pw\u007f-01234", "a C1 character": "pw\u0085-01234"} {
				got := w.enrol(admin, "odd-a", pw, "ReadOnly")
				w.wantPropRefusal("a password holding "+what, got, f.forms.Format, "Password")
				if escaped, _ := json.Marshal(pw); strings.Contains(string(got.Body), string(escaped[1:len(escaped)-1])) ||
					strings.Contains(string(got.Body), "-01234") {
					t.Errorf("%s: the refusal of a password holding %s echoes it", f.name, what)
				}
			}
			w.enrolled("odd-a", "pw-\u202e-01234", "ReadOnly")
			w.wantLogsIn("a password holding a bidirectional override", "odd-a", "pw-\u202e-01234")
		})
	})
	t.Run("a body the view could not read is refused whole, and a value it should not have passed is too", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			before := w.roster()
			rest := `"Password":"pw-x-01234","RoleId":"ReadOnly"}`
			for what, body := range map[string]string{
				"an overlong encoding in the name": "{\"UserName\":\"ov\xc0\xafer\"," + rest,
				"the name twice":                   `{"UserName":"one-b","UserName":"two-c",` + rest,
				"truncated":                        `{"UserName":"tr-e","Password":"pw-x-01234","Ro`,
			} {
				w.wantRefusal("a body holding "+what, w.writeAs("POST", acctsPath, []byte(body), nil), f.forms.Malformed)
			}
			for what, write := range map[string]*controller.Write{
				"an overlong encoding in the name":   hand("\"ov\xc0\xafer\"", `"pw-x-01234"`),
				"a lone surrogate in the name":       hand(`"lo\ud800ne"`, `"pw-x-01234"`),
				"an escaped right-to-left override":  hand(`"adm\u202eni"`, `"pw-x-01234"`),
				"an escaped NUL in the password":     hand(`"sur-h"`, `"pw\u0000-01234"`),
				"a name that is not one JSON string": hand(`"ab"cd"`, `"pw-x-01234"`),
				"an empty password value":            hand(`"sur-k"`, ``),
				"an empty Enabled value": {Props: append(hand(`"sur-l"`, `"pw-x-01234"`).Props,
					controller.Property{Pointer: "/Enabled"})},
			} {
				if got := w.writeAs("POST", acctsPath, nil, write); got.Status == http.StatusCreated || got.Status < 400 {
					t.Errorf("%s: a write holding %s = %d %q, want a refusal", f.name, what, got.Status, got.Body)
				}
			}
			if after := w.roster(); !slices.Equal(after, before) {
				t.Errorf("%s: refused bodies changed the collection from %q to %q", f.name, before, after)
			}
			w.wantUnmodelled("refused bodies")
		})
	})
	t.Run("each property a create sets has its type", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			for _, c := range []struct{ body, prop string }{
				{`{"UserName":7,"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":null,"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":["ty-a"],"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":{"x":"ty-a"},"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":{"":"ty-a"},"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":"ty-e","Password":{"":"pw-x-01234"},"RoleId":"ReadOnly"}`, "Password"},
				{`{"UserName":"ty-b","Password":12345678,"RoleId":"ReadOnly"}`, "Password"},
				{`{"UserName":"ty-c","Password":"pw-x-01234","RoleId":true}`, "RoleId"},
				{`{"UserName":"ty-d","Password":"pw-x-01234","RoleId":"ReadOnly","Enabled":"true"}`, "Enabled"},
			} {
				w.wantPropRefusal(c.body, w.write("POST", acctsPath, c.body), f.forms.TypeError, c.prop)
			}
			for _, c := range []struct{ body, prop string }{
				{`{"Password":"pw-x-01234","RoleId":"ReadOnly"}`, "UserName"},
				{`{"UserName":"mi-a","RoleId":"ReadOnly"}`, "Password"},
				{`{"UserName":"mi-b","Password":"pw-x-01234"}`, "RoleId"},
			} {
				w.wantPropRefusal(c.body, w.write("POST", acctsPath, c.body), f.forms.Missing, c.prop)
			}
			if got := len(w.roster()); got != len(configured) {
				t.Errorf("%s: refused creates left %d accounts listed, want %d", f.name, got, len(configured))
			}
			w.wantUnmodelled("type and missing refusals")
		})
	})
	t.Run("a property a create does not take is refused and listed as unmodelled", func(t *testing.T) {
		forAccounts(t, func(f family, w *wrig, p policy) {
			got := w.write("POST", acctsPath, `{"UserName":"un-a","Password":"pw-x-01234","RoleId":"ReadOnly",`+
				`"Description":"x"}`)
			w.wantPropRefusal("a create setting Description", got, f.forms.NotWritable, "Description")
			w.wantShutOut("the account refused for Description", "un-a", "pw-x-01234")
			w.wantUnmodelled("a create setting Description",
				controller.UnmodelledWrite{Method: "POST", Path: acctsPath, Property: "Description", Count: 1})
		})
	})
}

func TestAccountGates(t *testing.T) {
	forAccounts(t, func(f family, w *wrig, p policy) {
		loc := w.enrolled("gated-a", "pw-a-01234", "ReadOnly")
		w.sim.Lockdown(true)
		w.wantRefusal("a create in lockdown", w.enrol(admin, "gated-b", "pw-b-01234", "ReadOnly"), f.forms.Lockdown)
		w.wantRefusal("a delete in lockdown", w.write("DELETE", loc, ""), f.forms.Lockdown)
		w.wantShutOut("the account refused in lockdown", "gated-b", "pw-b-01234")
		w.wantLogsIn("the account kept in lockdown", "gated-a", "pw-a-01234")
		w.sim.Lockdown(false)
		w.sim.Reset()
		w.wantNotReady("a create while booting", w.enrol(admin, "gated-c", "pw-c-01234", "ReadOnly"))
		w.after(bootPause)
		w.enrolled("gated-c", "pw-c-01234", "ReadOnly")
		w.wantLogsIn("a created account after the controller's reset", "gated-a", "pw-a-01234")
	})
}

func TestAccountCap(t *testing.T) {
	w := acctRig(t, families[1], acctTree(acctMap, acctRoles, policyB))
	var made []string
	for n := len(configured); n < controller.MaxAccounts; n++ {
		made = append(made, w.enrolled(fmt.Sprintf("cap-%d", n), "pw-cap-01", "ReadOnly"))
	}
	w.wantRefusal("a create past the cap", w.enrol(admin, "cap-over", "pw-cap-01", "ReadOnly"), formsB.Limit)
	w.wantShutOut("the account past the cap", "cap-over", "pw-cap-01")
	w.wantDone("a delete at the cap", w.write("DELETE", made[0], ""))
	w.enrolled("cap-over", "pw-cap-01", "ReadOnly")
	w.wantUnmodelled("creates at the cap")
}

// failAs sends one login of user with a wrong password, by session or by Basic.
func (w *wrig) failAs(user string, basic bool) {
	w.t.Helper()
	if basic {
		if got := w.basicGet(user, "wrong-pw-0"); got.Status != w.f.rules.Unauthorized.Status {
			w.t.Fatalf("%s: a wrong Basic login = %d", w.f.name, got.Status)
		}
		return
	}
	if got := w.sessionFor(user, "wrong-pw-0"); got.Status != w.f.rules.LoginRefused.Status {
		w.t.Fatalf("%s: a wrong session login = %d", w.f.name, got.Status)
	}
}

func (w *wrig) failTimes(user string, n int) {
	w.t.Helper()
	for k := range n {
		w.failAs(user, k%2 == 1)
	}
}

func TestAccountLockout(t *testing.T) {
	const who, pw = "lock-a", "pw-lock-01"
	for i, f := range families {
		p := policies[i]
		n := p["AccountLockoutThreshold"].(int)
		hold, reset := p.seconds("AccountLockoutDuration"), p.seconds("AccountLockoutCounterResetAfter")
		fresh := func(t *testing.T) (*wrig, string) {
			t.Helper()
			w := acctRig(t, f, acctTree(acctMap, acctRoles, p))
			return w, w.enrolled(who, pw, "Operator")
		}
		t.Run(f.name+": the threshold-th failure locks until the duration has passed on the node clock", func(t *testing.T) {
			w, loc := fresh(t)
			tok, _ := w.login(controller.Account{UserName: who, Password: pw})
			w.failTimes(who, n)
			w.wantShutOut("the right password while locked", who, pw)
			if v := w.member(loc); v.Locked == nil || !*v.Locked {
				t.Errorf("%s: the locked account reads Locked %v", f.name, v.Locked)
			}
			w.wantReads(f.name+": a session made before the lock", tok)
			w.wantLogsIn("another account while one is locked", admin2.UserName, admin2.Password)
			w.after(hold - time.Nanosecond)
			w.wantShutOut("the right password a moment before the lock ends", who, pw)
			w.after(time.Nanosecond)
			w.wantLogsIn("the right password once the lock ends", who, pw)
			if v := w.member(loc); v.Locked == nil || *v.Locked {
				t.Errorf("%s: the account reads Locked %v after its lock", f.name, v.Locked)
			}
			w.failTimes(who, n-1)
			w.wantLogsIn("one short of the threshold after a lock", who, pw)
		})
		t.Run(f.name+": one short of the threshold does not lock, and a success starts the count again", func(t *testing.T) {
			w, _ := fresh(t)
			w.failTimes(who, n-1)
			w.wantLogsIn("one short of the threshold", who, pw)
			w.failTimes(who, n-1)
			w.wantLogsIn("one short again after a success", who, pw)
		})
		t.Run(f.name+": failures while locked neither count nor lengthen the lock", func(t *testing.T) {
			w, _ := fresh(t)
			w.failTimes(who, n)
			w.after(hold / 2)
			w.failTimes(who, 3*n)
			w.after(hold - hold/2)
			w.failTimes(who, n-1)
			w.wantLogsIn("one short of the threshold at the lock's first end", who, pw)
		})
		t.Run(f.name+": the count starts again once reset-after has passed since the last failure", func(t *testing.T) {
			w, _ := fresh(t)
			w.failTimes(who, n-1)
			w.after(reset)
			w.failAs(who, false)
			w.wantLogsIn("a failure reset-after past the last", who, pw)
			w, _ = fresh(t)
			w.failTimes(who, n-1)
			w.after(reset - time.Nanosecond)
			w.failAs(who, true)
			w.wantShutOut("a failure a moment inside reset-after", who, pw)
		})
		t.Run(f.name+": a configured account locks as a created one does", func(t *testing.T) {
			w, _ := fresh(t)
			w.failTimes(viewer.UserName, n)
			w.wantShutOut("the configured account while locked", viewer.UserName, viewer.Password)
			w.after(hold)
			w.wantLogsIn("the configured account after its lock", viewer.UserName, viewer.Password)
		})
		t.Run(f.name+": asking whether a request is relayed counts no failure", func(t *testing.T) {
			w, _ := fresh(t)
			asked := func(password string) bool {
				return w.sim.Relays(&controller.Request{Method: "GET", Path: relayedWrite,
					Header: []wire.Header{basicRaw(who + ":" + password)}})
			}
			for range n {
				if asked("wrong-pw-1") {
					t.Fatalf("%s: a wrong password is relayed", f.name)
				}
			}
			w.wantLogsIn("after asking with wrong passwords", who, pw)
			w.failTimes(who, n)
			if asked(pw) {
				t.Errorf("%s: the right password of a locked account is relayed", f.name)
			}
			w.after(hold)
			if !asked(pw) {
				t.Errorf("%s: the right password is not relayed", f.name)
			}
		})
		t.Run(f.name+": a wrong password on a write counts as on a read", func(t *testing.T) {
			w, _ := fresh(t)
			for range n {
				if got := w.write("PATCH", typedSystem, `{"AssetTag":"x"}`, basicRaw(who+":wrong-pw-1")); !isForm(got,
					f.rules.Unauthorized) {
					t.Fatalf("%s: a write with a wrong password = %d", f.name, got.Status)
				}
			}
			w.wantShutOut("after wrong passwords on writes", who, pw)
		})
	}
	t.Run("a lock clears the count even where reset-after outlasts it", func(t *testing.T) {
		p := policyA.with("AccountLockoutDuration", 10, "AccountLockoutCounterResetAfter", 60)
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, p))
		w.enrolled(who, pw, "Operator")
		w.failTimes(who, 3)
		w.after(5 * time.Second)
		w.failTimes(who, 2)
		w.after(5 * time.Second)
		w.failTimes(who, 2)
		w.wantLogsIn("two failures after a lock whose reset-after has not passed", who, pw)
	})
	t.Run("a threshold or duration of zero, not captured, or unusable, never locks", func(t *testing.T) {
		for what, p := range map[string]policy{
			"a zero threshold":             policyA.with("AccountLockoutThreshold", 0),
			"no threshold":                 policyA.with("AccountLockoutThreshold", nil),
			"a threshold that is a string": policyA.with("AccountLockoutThreshold", "3"),
			"a negative threshold":         policyA.with("AccountLockoutThreshold", -3),
			"a zero duration":              policyA.with("AccountLockoutDuration", 0),
			"no duration":                  policyA.with("AccountLockoutDuration", nil),
		} {
			w := acctRig(t, families[0], acctTree(acctMap, acctRoles, p))
			w.enrolled(who, pw, "Operator")
			w.failTimes(who, 10)
			w.wantLogsIn(what+": after ten failures", who, pw)
		}
	})
	t.Run("a controller that does not model writes locks out by the captured policy too", func(t *testing.T) {
		r := rigged(t, rulesA, acctTree(acctMap, acctRoles, policyA), "seed-replay-lockout")
		for range 3 {
			r.do("POST", sessionsPath, loginOf(viewer.UserName, "wrong-pw-0"))
		}
		r.wantForm("the right password while locked", r.do("POST", sessionsPath, loginBody(viewer)), rulesA.LoginRefused)
		r.clk.Advance(policyA.seconds("AccountLockoutDuration"))
		wantStatus(t, r.do("POST", sessionsPath, loginBody(viewer)), http.StatusCreated, "the right password once the lock ends")
	})
	t.Run("logins of names no account holds lock nothing out", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		for k := range 50 {
			w.failAs(fmt.Sprintf("ghost-%d", k%5), k%2 == 0)
		}
		w.enrolled("ghost-0", pw, "Operator")
		w.wantLogsIn("an account created under a name guessed at before", "ghost-0", pw)
	})
}

// forAccounts runs check once for each family, on a fresh account rig over that family's policy.
func forAccounts(t *testing.T, check func(f family, w *wrig, p policy)) {
	t.Helper()
	for i, f := range families {
		check(f, acctRig(t, f, acctTree(acctMap, acctRoles, policies[i])), policies[i])
	}
}

// An account is tagged by what it reads as where the captured accounts are, and where none is captured. Its tag is never the
// captured one, which is of another body, and the body repeats it where the captured body or the family does.
func TestAccountTag(t *testing.T) {
	const kept = `"c1"`
	for _, c := range []struct {
		name      string
		tag, body string // of the account captured
		none      bool   // no account is captured
		rule      profile.ETag
		want      string // of the tag, "" for none
		inBody    bool
	}{
		{name: "none captured", none: true, want: `^"[0-9a-f]{32}"$`},
		{name: "captured with no tag"},
		{name: "captured with one", tag: kept, want: `^"[0-9a-f]{32}"$`},
		{name: "captured with one in its body too", tag: kept, body: `,"@odata.etag":"\"c1\""`, want: `^"[0-9a-f]{32}"$`,
			inBody: true},
		{name: "by the family's rule", tag: kept, rule: profile.ETag{Digits: 10, Upper: true, InBody: profile.AsHeader},
			want: `^"[0-9A-F]{10}"$`, inBody: true},
		{name: "of a family that keeps its tags", tag: kept, rule: profile.ETag{Kept: true}, want: `^"[0-9a-f]{32}"$`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := acctTree(acctMap, acctRoles, policyA)
			if !c.none {
				tree = withAccount(tree, c.tag, c.body)
			}
			ss := sessionsFrom([]byte("seed-tag"), configured, families[0].rules)
			w := writeRigOn(t, families[0], tree, controller.WithSessions(ss),
				controller.WithBinding(controller.Binding{ETag: func(string) profile.ETag { return c.rule }}))
			got := w.read(acctsPath + "/2")
			tag := valueOf(got, "ETag")
			if c.want == "" && tag != "" || c.want != "" && !regexp.MustCompile(c.want).MatchString(tag) {
				t.Errorf("the account is tagged %q, want %q", tag, c.want)
			}
			if body, ok := valueAt(t, got, "/@odata.etag"); ok != c.inBody || ok && body != strconv.Quote(tag) {
				t.Errorf("the body holds the tag %s (%v), want that of the head: %v", body, ok, c.inBody)
			}
		})
	}
	t.Run("a create answers with the tag that a read gives", func(t *testing.T) {
		w := acctRig(t, families[0], acctTree(acctMap, acctRoles, policyA))
		made := w.enrol(admin, "maker-h", "pw-h-02468", "Operator")
		if tag := valueOf(made, "ETag"); tag == "" || tag != valueOf(w.read(valueOf(made, "Location")), "ETag") {
			t.Errorf("the create is tagged %q, want the tag of the account", tag)
		}
	})
}

// A PATCH of an account under a tag that it had is refused, as one of any resource is, where the family has a form for it.
func TestAccountPrecondition(t *testing.T) {
	for _, f := range families {
		w := writeRigOn(t, f, acctTree(acctMap, acctRoles, policyA), controller.WithSessions(
			sessionsFrom([]byte("seed-accounts-"+f.name), configured, f.rules)), preconditioned(t, stale))
		at := w.enrolled("maker-h", "pw-h-02468", "Operator")
		under := func(tag string) controller.Answer {
			return w.write("PATCH", at, `{"Password":"pw-h-13579"}`, basicFor(admin), wire.Header{Name: "If-Match", Value: tag})
		}
		w.wantRefusal("a password under another tag", under(`"t0"`), stale)
		w.wantLogsIn("after the refusal", "maker-h", "pw-h-02468")
		w.wantDone("a password under the account's tag", under(valueOf(w.read(at), "ETag")))
	}
}
