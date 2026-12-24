// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/testing/local"
)

// SystemsAt is the path of the systems collection.
const SystemsAt = "/redfish/v1/Systems"

// LevelsOne is the query that expands a resource one level.
const LevelsOne = "$expand=.($levels=1)"

// LevelsTwo is the query that expands a resource two levels.
const LevelsTwo = "$expand=.($levels=2)"

// PlantedMark is planted in hostile queries; no answer may carry it.
const PlantedMark = "TytoQueryMarker"

// Manual is v as a profile value a person stated.
func Manual[T any](v T) profile.Value[T] { return profile.Value[T]{V: v, From: profile.Manual} }

// RedfishRefusal is a refusal of status, in the Redfish error form, that names message.
func RedfishRefusal(status int, message string) profile.Refusal {
	return profile.Refusal{Status: status, Form: profile.Redfish, Message: message}
}

// ServedQueries honour every parameter, $expand to levels; each refusal differs from the others in status or
// message, so a test can tell which one answered.
func ServedQueries(levels int) profile.Queries {
	return profile.Queries{
		Expand: map[string]profile.Value[profile.Expansion]{"": Manual(profile.Expansion{Levels: levels,
			Refusal: RedfishRefusal(501, "QueryNotSupportedOnResource")})},
		Select: Manual(profile.Rule{Support: profile.Served}),
		TopSkip: Manual(profile.Rule{Support: profile.Served, Most: 1000,
			Refusal: RedfishRefusal(400, "QueryNotSupportedOnResource")}),
		Only:        Manual(profile.Rule{Support: profile.Served, Refusal: RedfishRefusal(400, "QueryNotSupportedOnResource")}),
		Unknown:     Manual(RedfishRefusal(501, "QueryParameterValueFormatError")),
		Malformed:   Manual(RedfishRefusal(400, "QueryParameterValueFormatError")),
		Range:       Manual(RedfishRefusal(400, "QueryParameterOutOfRange")),
		Combination: Manual(RedfishRefusal(400, "QueryCombinationInvalid")),
	}
}

// QueriedTable is table with every profile's queries set to bmc and its relayed controller's to relay.
func QueriedTable(table profile.Table, bmc, relay profile.Queries) profile.Table {
	out := profile.Table{Defaults: map[string]profile.Profile{}, Images: map[profile.Key]profile.Profile{},
		Rules: table.Rules, Origins: table.Origins}
	set := func(p profile.Profile) profile.Profile {
		p.Queries = bmc
		relays := maps.Clone(p.Relays)
		for id, rl := range relays {
			rl.Queries = relay
			relays[id] = rl
		}
		p.Relays = relays
		return p
	}
	for k, p := range table.Defaults {
		out.Defaults[k] = set(p)
	}
	for k, p := range table.Images {
		out.Images[k] = set(p)
	}
	return out
}

// SpliceMember is the object body with its top-level member name's value replaced by what with gives.
func SpliceMember(body []byte, name string, with func([]byte) ([]byte, bool)) ([]byte, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, false
	}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, false
		}
		key := tok.String()
		raw, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		if key != name {
			continue
		}
		end := int(dec.InputOffset())
		v, ok := with(slices.Clone(raw))
		if !ok {
			return nil, false
		}
		return slices.Concat(body[:end-len(raw)], v, body[end:]), true
	}
	return nil, false
}

// Redumped is the capture directory at path with its records as edit leaves them, each Content-Length set to its body's.
func Redumped(t *testing.T, path string, edit func([]answerer.Record) []answerer.Record) string {
	t.Helper()
	read, err := fixtures.ReadCrawl(path)
	testkit.Must(t, err)
	recs := edit(read)
	for i := range recs {
		recs[i].Headers = slices.Clone(recs[i].Headers)
		for j, h := range recs[i].Headers {
			if strings.EqualFold(h.Name, "Content-Length") {
				recs[i].Headers[j].Value = fmt.Sprint(len(recs[i].Body))
			}
		}
	}
	return admitted.Dumped(t, recs)
}

// Fanned is recs with the resource at from linking target n times, a pad of pad bytes beside, and target's body padded to
// its own size.
func Fanned(t *testing.T, recs []answerer.Record, from, target string, n, pad, size int) []answerer.Record {
	t.Helper()
	insert := func(path, members string) {
		i := RecordAt(t, recs, path)
		recs[i].Body = slices.Concat([]byte("{"), []byte(members), recs[i].Body[1:])
	}
	if size > 0 {
		has := len(recs[RecordAt(t, recs, target)].Body)
		insert(target, `"TytoGrow":"`+strings.Repeat("g", max(size-has-14, 0))+`",`)
	}
	refs := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"`+target+`"},`, n), ",")
	insert(from, `"TytoPad":"`+strings.Repeat("p", pad)+`","TytoFan":[`+refs+"],")
	return recs
}

// RelayedBy is the id of the controller p relays, or "" where it relays none.
func RelayedBy(p profile.Profile) string {
	if ids := slices.Sorted(maps.Keys(p.Relays)); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// RelayOf is the profile's relayed controller.
func RelayOf(p profile.Profile) profile.Relay { return p.Relays[RelayedBy(p)] }

// MarksOf is the fingerprint the family s was imported as reads its controllers' answers by, among table's.
func MarksOf(table profile.Table, s *importer.Store) profile.Fingerprint {
	return table.Rules[s.Family()].Fingerprint
}

// BundleStep is the bundle a scenario moves its machine to, with the machine switches its capture takes there.
type BundleStep struct {
	Bundle string
	On     []string
}

// NodeAdmin is the account the node tests log in as.
var NodeAdmin = controller.Account{UserName: "node-operator", Password: "node-pw-0123", RoleID: "Administrator"}

// NodeRules are the session limits and the refusal forms the node tests give their profiles, each answer distinct, so
// a test can tell which one it was served.
var NodeRules = struct {
	Cap                                                                 int
	Timeout                                                             time.Duration
	Unauthorized, LoginRefused, Refused, NotFound, Malformed, Forbidden controller.Answer
}{
	Cap: 4, Timeout: 1800 * time.Second,
	Unauthorized: controller.Answer{Status: 401, Body: []byte(`{"error":{"code":"node-unauthorized"}}`),
		Header: []wire.Header{{Name: "OData-Version", Value: "4.0"}, {Name: "OData-Version", Value: "4.0"},
			{Name: "WWW-Authenticate", Value: `Sigil realm="node-realm"`}}},
	LoginRefused: controller.Answer{Status: 401, Body: []byte(`{"error":{"code":"node-login"}}`)},
	Refused:      controller.Answer{Status: 503, Header: []wire.Header{{Name: "Retry-After", Value: "9"}}},
	NotFound:     controller.Answer{Status: 404, Body: []byte(`<html>node-gone</html>`)},
	Malformed:    controller.Answer{Status: 400, Body: []byte(`{"error":{"code":"node-malformed"}}`)},
	Forbidden:    controller.Answer{Status: 403},
}

// SessionCapture is a capture of the root's links, a SessionService holding timeout seconds, and a session collection that
// lists only the crawler's dead session.
func SessionCapture(timeout int) Answers {
	link := func(p string) string { return `{"@odata.id":"` + p + `"}` }
	return Answers{
		"/redfish/v1": Captured200(`{"@odata.id":"/redfish/v1","Id":"RootService","Systems":`+link(SystemsAt)+
			`,"Chassis":`+link("/redfish/v1/Chassis")+`,"Managers":`+link("/redfish/v1/Managers")+
			`,"TelemetryService":`+link("/redfish/v1/TelemetryService")+`,"SessionService":`+
			link("/redfish/v1/SessionService")+`,"Links":{"Sessions":`+link(SessionsAt)+`}}`,
			wire.Header{Name: "date", Value: StaleDate}),
		SystemsAt:              Captured200(`{"@odata.id":"/redfish/v1/Systems","Members":[],"Members@odata.count":0}`),
		"/redfish/v1/Chassis":  Captured200(`{"@odata.id":"/redfish/v1/Chassis","Members":[],"Members@odata.count":0}`),
		"/redfish/v1/Managers": Captured200(`{"@odata.id":"/redfish/v1/Managers","Members":[],"Members@odata.count":0}`),
		"/redfish/v1/SessionService": Captured200(`{"@odata.id":"/redfish/v1/SessionService","SessionTimeout":` +
			strconv.Itoa(timeout) + `,"Sessions":` + link(SessionsAt) + `}`),
		SessionsAt: Captured200(`{"@odata.id":"` + SessionsAt + `","Members":[` + link(SessionsAt+"/SYNTHSESSION01") +
			`],"Members@odata.count":1}`),
	}
}

// WithRules is sessionFamily's profile with nodeRules for its sessions' limits and refusals, a guard no failsafe
// races, and edit applied.
func WithRules(t *testing.T, edit func(*profile.Profile)) profile.Table {
	t.Helper()
	p := local.TestRoost(t).Defaults[SessionFamily]
	form := func(a controller.Answer) profile.Value[profile.Answer] {
		return profile.Value[profile.Answer]{V: profile.Answer{Status: a.Status, Headers: headPairs(a.Header),
			Body: string(a.Body)}}
	}
	family := p.Sessions
	p.Sessions = profile.Sessions{
		Cap: profile.Value[int]{V: NodeRules.Cap}, Timeout: profile.Value[time.Duration]{V: NodeRules.Timeout},
		Unauthorized: form(NodeRules.Unauthorized), LoginRefused: form(NodeRules.LoginRefused),
		Full: form(NodeRules.Refused), NotFound: form(NodeRules.NotFound), Malformed: form(NodeRules.Malformed),
		Forbidden: form(NodeRules.Forbidden), Logout: family.Logout, Session: family.Session, Token: family.Token,
		Collection: family.Collection,
	}
	p.Listener.Guard.V = time.Hour
	if edit != nil {
		edit(&p)
	}
	return profile.Table{Defaults: map[string]profile.Profile{SessionFamily: p}}
}

// Relaying is table with the relays of the family of every profile as relays gives them from the profile's own.
func Relaying(table profile.Table, relays func(map[string]profile.Relay) map[string]profile.Relay) profile.Table {
	out := profile.Table{Defaults: map[string]profile.Profile{}, Images: map[profile.Key]profile.Profile{}, Rules: table.Rules,
		Origins: table.Origins}
	clone := func(r map[string]profile.Relay) map[string]profile.Relay {
		if r == nil {
			return map[string]profile.Relay{}
		}
		return maps.Clone(r)
	}
	for k, p := range table.Defaults {
		p.Relays = relays(clone(p.Relays))
		out.Defaults[k] = p
	}
	for k, p := range table.Images {
		p.Relays = relays(clone(p.Relays))
		out.Images[k] = p
	}
	return out
}

// SessionFamily is the test roost's family the session captures are of: one whose not-found answer is a fixed page, naming
// no path.
const SessionFamily = "levels"

// Defect is a capture declaration that the body at path breaks in the way breaks names, which is raw YAML.
func Defect(path, breaks string) string { return `{path: "` + path + `", breaks: ` + breaks + "}" }

// Resolved is the start of the platform tree on the roost at dir, as admission resolves it.
func Resolved(t *testing.T, dir, tree string) (*admission.Resolved, error) {
	t.Helper()
	return admitted.Resolved(dir, admission.Request{Platform: tree})
}

// Reference is one capture to serve, and the families it is served on.
type Reference struct {
	Name  string
	Store *importer.Store
	Table profile.Table
}

// PlantedColon is a MAC address, in its colon form, that a capture is given to be found by its bare form.
const PlantedColon = "02:00:00:A1:B2:C3"

// PlantedBare is PlantedColon without its separators.
const PlantedBare = "020000A1B2C3"
