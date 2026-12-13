// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/platform/profile"
)

const (
	servicePath = "/redfish/v1/SessionService"
	probeTarget = "/redfish/v1/Systems"
)

func familyProfile() profile.Profile {
	var p profile.Profile
	p.Errors.NotFound = profile.Value[profile.Form]{V: profile.Page, From: profile.Manual}
	p.Sessions.Timeout = profile.Value[time.Duration]{V: time.Hour, From: profile.Provisional}
	p.Sessions.Unauthorized = profile.Value[profile.Answer]{V: profile.Answer{Status: 401, Body: "family"}, From: profile.Manual}
	return p
}

func sessionService(timeout string) controller.Recorded {
	return one{servicePath, controller.Resource{Status: 200, Body: []byte(`{"SessionTimeout":` + timeout + `}`)}}
}

func probe(id capdir.ProbeID, target string, status int, form importer.BodyClass, body string) importer.Probe {
	return importer.Probe{ID: id, Target: target, Answer: &importer.Resource{Status: status, Form: form, Body: []byte(body),
		Headers: []importer.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "ETag", Value: `"x"`}}}}
}

func TestLearn(t *testing.T) {
	probes := []importer.Probe{
		probe(capdir.ProbeUnknownPath, "/redfish/v1/nope", 404, importer.FormRedfish, `{"error":{}}`),
		probe(capdir.ProbeUnknownChassis, "/redfish/v1/Chassis/nope", 404, importer.FormEmpty, ""),
		probe(capdir.ProbeNoCredentials, probeTarget, 401, importer.FormRedfish, `{"error":{"at":"`+probeTarget+`"}}`),
	}
	t.Run("the capture's probes and timeout are the profile's, each from the capture", func(t *testing.T) {
		got, path := generate.Learn(familyProfile(), sessionService("300"), probes)
		if want := (profile.Value[profile.Form]{V: profile.Redfish, From: profile.Capture}); got.Errors.NotFound != want {
			t.Errorf("not found = %+v, want %+v", got.Errors.NotFound, want)
		}
		chassis := got.Errors.Members["ChassisCollection"]
		if want := (profile.Value[profile.Form]{V: profile.Empty, From: profile.Capture}); chassis != want {
			t.Errorf("an unknown chassis = %+v, want %+v", chassis, want)
		}
		want := profile.Answer{Status: 401, Headers: [][]string{{"Content-Type", "application/json"}},
			Body: `{"error":{"at":"` + probeTarget + `"}}`}
		if u := got.Sessions.Unauthorized; u.From != profile.Capture || u.V.Status != 401 || u.V.Body != want.Body ||
			len(u.V.Headers) != 1 || u.V.Headers[0][0] != "Content-Type" || path != probeTarget {
			t.Errorf("unauthorised = %+v at %q, want %+v at %q, no ETag, from the capture", u, path, want, probeTarget)
		}
		if want := (profile.Value[time.Duration]{V: 300 * time.Second, From: profile.Capture}); got.Sessions.Timeout != want {
			t.Errorf("timeout = %+v, want %+v", got.Sessions.Timeout, want)
		}
	})
	t.Run("what the capture does not show keeps the family's", func(t *testing.T) {
		family := familyProfile()
		other := []importer.Probe{
			probe(capdir.ProbeUnknownPath, "/redfish/v1/nope", 200, importer.FormRedfish, `{}`),
			{ID: capdir.ProbeUnknownChassis, Target: "/redfish/v1/Chassis/nope"},
			probe(capdir.ProbeNoCredentials, probeTarget, 401, importer.FormRedfish, `{"error":{"at":"elsewhere"}}`),
		}
		got, path := generate.Learn(family, sessionService("0"), other)
		if got.Errors.NotFound != family.Errors.NotFound || len(got.Errors.Members) != 0 {
			t.Errorf("errors = %+v, want the family's: a probe that is no 404, or has no answer, shows no form", got.Errors)
		}
		if !reflect.DeepEqual(got.Sessions.Unauthorized, family.Sessions.Unauthorized) || path != "" {
			t.Errorf("unauthorised = %+v at %q, want the family's: its body names no target", got.Sessions.Unauthorized, path)
		}
		if got.Sessions.Timeout != family.Sessions.Timeout {
			t.Errorf("timeout = %+v, want the family's for a SessionTimeout of 0", got.Sessions.Timeout)
		}
		if got, _ := generate.Learn(family, one{}, nil); got.Sessions.Timeout != family.Sessions.Timeout {
			t.Errorf("timeout = %+v, want the family's with no SessionService captured", got.Sessions.Timeout)
		}
	})
}

// The unauthorised answer a capture's no-credentials probe holds is the profile's only where it is a 401 whose body names
// the probe's own target, as the server writes it; any other probe leaves the family's form, which the status lists.
func TestLearnUnauthorised(t *testing.T) {
	family := familyProfile().Sessions
	probed := func(status int, body string) []importer.Probe {
		return []importer.Probe{{ID: capdir.ProbeNoCredentials, Target: probeTarget, Answer: &importer.Resource{Status: status,
			Headers: []importer.Header{{Name: "WWW-Authenticate", Value: `Sigil realm="probe"`}}, Body: []byte(body)}}}
	}
	naming := `{"error":{"message":"The resource at the URI '` + probeTarget + `' is unauthorized.","MessageArgs":["` +
		probeTarget + `"]}}`
	for name, c := range map[string]struct {
		probes   []importer.Probe
		captured bool
	}{
		"a 401 naming its target":         {probed(401, naming), true},
		"a 401 naming a longer path":      {probed(401, strings.ReplaceAll(naming, probeTarget, probeTarget+"/1")), false},
		"a 401 with no body":              {probed(401, ""), false},
		"a 401 naming its target escaped": {probed(401, strings.ReplaceAll(naming, "/", `\/`)), false},
		"an answer that is not a 401":     {probed(200, naming), false},
		"no probe":                        {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			learned, path := generate.Learn(profile.Profile{Sessions: family}, sessionService("300"), c.probes)
			ss := learned.Sessions
			rows := profile.Profile{Sessions: ss}.Sourced(profile.Scope{})
			listed := slices.ContainsFunc(rows, func(s profile.Sourced) bool { return s.Name == "unauthorised form" })
			switch {
			case c.captured && (path != probeTarget || ss.Unauthorized.From != profile.Capture || listed ||
				ss.Unauthorized.V.Body != naming || ss.Unauthorized.V.Status != 401):
				t.Errorf("served %+v naming %q, listed %v; want the probe's answer naming the request's path", ss.Unauthorized,
					path, listed)
			case !c.captured && (path != "" || !reflect.DeepEqual(ss.Unauthorized, family.Unauthorized) || !listed):
				t.Errorf("served %+v naming %q, listed %v; want the family's form, listed", ss.Unauthorized, path, listed)
			}
		})
	}
}
