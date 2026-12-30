// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/machine/null"
)

type tree map[string]Resource

func (t tree) Captured(p string) (Resource, bool)  { r, ok := t[p]; return r, ok }
func (tree) Query(string, string) (Resource, bool) { return Resource{}, false }
func (tree) Example(profile.Form) (Resource, bool) { return Resource{}, false }
func (tree) Head() []wire.Header                   { return nil }

const boundsPath = "/redfish/v1/Managers/1/Oem/Vendor/Bounds"

// writeForms are the forms that a write needs.
func writeForms() profile.Writes {
	form := func(status int, message string) profile.Value[profile.Refusal] {
		return profile.Value[profile.Refusal]{V: profile.Refusal{Status: status, Form: profile.Redfish, Message: message}}
	}
	return profile.Writes{Done: form(204, "Success"), NotReady: form(503, "ServiceTemporarilyUnavailable"),
		Lockdown: form(403, "OperationNotAllowed"), NotWritable: form(400, "PropertyNotWritable"),
		NotInList: form(400, "PropertyValueNotInList"), TypeError: form(400, "PropertyValueTypeError"),
		Format: form(413, "PropertyValueFormatError"), Malformed: form(415, "MalformedJSON"),
		Unsupported: form(400, "ActionNotSupported"), Machine: form(409, "ResourceInUse"),
		Exists: form(409, "ResourceAlreadyExists"), Missing: form(400, "PropertyMissing"),
		Limit: form(400, "CreateLimitReachedForResource")}
}

func boundsSim(t *testing.T) *Sim {
	t.Helper()
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}},
		Body: []byte(`{"Note":"","Other":0}`)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	s, err := New(src, testErrs, null.New(clk), clk,
		WithSessions(Sessions{Seed: []byte("bounds"), Profile: logRules,
			Accounts: []Account{{UserName: "u", Password: "p", RoleID: "Administrator"}}}),
		WithWrites(Writes{Forms: writeForms(),
			Properties: map[Place]WriteRule{{Path: boundsPath, Pointer: "/Note"}: {Class: WriteStored}}}), WithBootTime("bmc", 0))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func patchProps(s *Sim, props ...Property) Answer {
	auth := wire.Header{Name: "Authorization", Value: "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))}
	return s.Do(context.Background(), &Request{Method: "PATCH", Path: boundsPath, Header: []wire.Header{auth},
		Body: []byte("{}"), Write: &Write{Props: props}})
}

func TestStoreValueBound(t *testing.T) {
	text := func(n int) json.RawMessage { return json.RawMessage(`"` + strings.Repeat("a", n-2) + `"`) }
	if got := patchProps(boundsSim(t), Property{Pointer: "/Note", Value: text(maxValue)}); got.Status != 204 {
		t.Errorf("a stored value of %d bytes = %d %q, want it applied", maxValue, got.Status, got.Body)
	}
	s := boundsSim(t)
	if got := patchProps(s, Property{Pointer: "/Note", Value: text(maxValue + 1)}); got.Status != 413 {
		t.Errorf("a stored value of %d bytes = %d %q, want the format refusal", maxValue+1, got.Status, got.Body)
	}
	if d := s.Save(); len(d.Store) != 0 {
		t.Errorf("after the refused value the store holds %+v", d.Store)
	}
	over := Durable{Store: []StoredValue{{Place: Place{Path: boundsPath, Pointer: "/Note"}, Value: text(maxValue + 1)}}}
	if err := s.Restore(over); !errors.Is(err, ErrDurable) {
		t.Errorf("restore of a value over the bound = %v, want ErrDurable", err)
	}
}

func TestUnmodelledBound(t *testing.T) {
	s := boundsSim(t)
	for i := range maxUnmodelled {
		patchProps(s, Property{Pointer: "/X" + strconv.Itoa(i), Value: json.RawMessage("1")})
	}
	if n := s.Unlisted(); n != 0 {
		t.Fatalf("%d writes unlisted with the list just full, want none", n)
	}
	patchProps(s, Property{Pointer: "/Beyond", Value: json.RawMessage("1")},
		Property{Pointer: "/Past", Value: json.RawMessage("1")})
	patchProps(s, Property{Pointer: "/X0", Value: json.RawMessage("1")})
	got := s.Unlisted()
	if l := s.Unmodelled(); len(l) != maxUnmodelled {
		t.Fatalf("%d unmodelled writes listed, want the cap, %d", len(l), maxUnmodelled)
	}
	for _, u := range s.Unmodelled() {
		if u.Property == "Beyond" || u.Property == "Past" {
			t.Errorf("a write past the cap is listed: %+v", u)
		}
	}
	if got != 2 {
		t.Errorf("%d writes unlisted past the cap, want the two", got)
	}
	if first := s.Unmodelled()[0]; first.Property != "X0" || first.Count != 2 {
		t.Errorf("the first entry is %+v, want X0 twice: a listed write still counts past the cap", first)
	}
}

func TestUnmodelledPerRequest(t *testing.T) {
	s := boundsSim(t)
	many := func(from, n int) []Property {
		var ps []Property
		for i := range n {
			ps = append(ps, Property{Pointer: "/Y" + strconv.Itoa(from+i), Value: json.RawMessage("1")})
		}
		return ps
	}
	patchProps(s, many(0, maxPerRequest)...)
	if l, n := len(s.Unmodelled()), s.Unlisted(); l != maxPerRequest || n != 0 {
		t.Fatalf("one PATCH of %d unclassified properties listed %d, left %d unlisted; want all listed", maxPerRequest, l,
			n)
	}
	patchProps(s, many(maxPerRequest, maxPerRequest+36)...)
	if l, n := len(s.Unmodelled()), s.Unlisted(); l != 2*maxPerRequest || n != 36 {
		t.Errorf("one PATCH of %d unclassified properties listed %d in all, left %d unlisted; want %d more listed and "+
			"36 unlisted", maxPerRequest+36, l, n, maxPerRequest)
	}
	patchProps(s, many(0, 2*maxPerRequest)...)
	if l, n := len(s.Unmodelled()), s.Unlisted(); l != 2*maxPerRequest || n != 36 {
		t.Errorf("a PATCH of %d listed properties listed %d, left %d unlisted; want each counted again", 2*maxPerRequest,
			l, n)
	}
}
