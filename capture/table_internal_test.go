// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/platform/profile"
)

// limitRows are the rows that hold a load-contract setting, which are the ones that can be raised or lowered.
func limitRows(rows []row) []row {
	return slices.DeleteFunc(slices.Clone(rows), func(rw row) bool { return !rw.inLimits() })
}

// sampleText are a value of each kind of limit that no field holds at zero, so the one field a row sets shows; a default
// could be zero.
var sampleText = map[string]string{"count": "7", "duration": "7s", "bytes": "7"}

// followed is the reason a Limits field is one the table's rows cannot follow, if it is.
func followed(f reflect.StructField) string {
	switch f.Type.Kind() {
	case reflect.Int, reflect.Int64:
		return ""
	}
	return fmt.Sprintf("%s is a %s, which no row's accessor is checked against", f.Name, f.Type.Kind())
}

// fieldsOf is the fields of Limits each row of rows sets when it reads its probe, by row, or the faults of the table.
func fieldsOf(rows []row, limits reflect.Type) (map[string]string, []string) {
	var faults []string
	owner := map[string]string{}
	for i := range limits.NumField() {
		if why := followed(limits.Field(i)); why != "" {
			faults = append(faults, why)
		}
	}
	for _, rw := range limitRows(rows) {
		var r Run
		probe, known := sampleText[rw.Type]
		if !known {
			faults = append(faults, rw.Name+" is a "+rw.Type+", which has no probe")
			continue
		}
		if err := rw.load(&r, probe); err != nil {
			faults = append(faults, rw.Name+" does not read "+probe)
			continue
		}
		got := reflect.ValueOf(r.Limits)
		var set []string
		for i := range got.NumField() {
			if !got.Field(i).IsZero() {
				set = append(set, limits.Field(i).Name)
			}
		}
		if len(set) != 1 {
			faults = append(faults, fmt.Sprintf("%s sets %v, want one field", rw.Name, set))
			continue
		}
		if prior, taken := owner[set[0]]; taken {
			faults = append(faults, fmt.Sprintf("%s and %s both set %s", prior, rw.Name, set[0]))
		}
		owner[set[0]] = rw.Name
	}
	for i := range limits.NumField() {
		if _, ok := owner[limits.Field(i).Name]; !ok {
			faults = append(faults, limits.Field(i).Name+" has no row")
		}
	}
	return owner, faults
}

func TestTableCoversLimits(t *testing.T) {
	limits := reflect.TypeFor[Limits]()
	t.Run("every field of Limits has one row, each row one field", func(t *testing.T) {
		if _, faults := fieldsOf(settings, limits); len(faults) > 0 {
			t.Error(faults)
		}
	})
}

// textField is the one string field of Run that rw sets when it reads text, or why there is not one.
func textField(rw row, text string) (string, error) {
	var r Run
	if err := rw.load(&r, text); err != nil {
		return "", err
	}
	got := reflect.ValueOf(r)
	var set []string
	for i := range got.NumField() {
		if f := got.Field(i); f.Kind() == reflect.String && f.String() == text {
			set = append(set, got.Type().Field(i).Name)
		}
	}
	if len(set) != 1 {
		return "", fmt.Errorf("%s sets %v, want one field", rw.Name, set)
	}
	if saved := rw.save(&r); saved != text {
		return "", fmt.Errorf("%s saves %q after reading %q", rw.Name, saved, text)
	}
	return set[0], nil
}

func TestTableCoversText(t *testing.T) {
	fields := map[string]string{"label": "Platform", "controller": "Role", "note": "Note", "family": "FamilyName"}
	t.Run("each text setting reads into its own field of the run and is recorded from it", func(t *testing.T) {
		for name, want := range fields {
			rw, ok := rowOf(name)
			if !ok || rw.key == "" {
				t.Errorf("%s is no setting the journal records", name)
				continue
			}
			if got, err := textField(rw, "probe "+name); err != nil || got != want {
				t.Errorf("%s reads into %q (%v), want %s", name, got, err, want)
			}
		}
	})
}

// raisedFaults are the rows of rows a resume may raise that are no limit, and the want of any it may raise.
func raisedFaults(rows []row) []string {
	var faults []string
	raised := 0
	for _, rw := range rows {
		if rw.resume != resumeRaised {
			continue
		}
		raised++
		if !rw.inLimits() {
			faults = append(faults, rw.Name+" is raised on a resume but is no limit")
		}
	}
	if raised == 0 {
		faults = append(faults, "no setting is raised on a resume")
	}
	return faults
}

func TestTableRowsReachTheFormat(t *testing.T) {
	zero := limits(Limits{})
	t.Run("a row's value is recorded in capture.json, each field by a row", func(t *testing.T) {
		got := reflect.ValueOf(limits(DefaultLimits()))
		for i := range got.NumField() {
			if reflect.DeepEqual(got.Field(i).Interface(), reflect.ValueOf(zero).Field(i).Interface()) {
				t.Errorf("capdir.Limits field %s is the zero value with every default read", got.Type().Field(i).Name)
			}
		}
		for _, rw := range limitRows(settings) {
			var r Run
			if err := rw.load(&r, rw.Default); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(limits(r.Limits), zero) {
				t.Errorf("%s is read and recorded nowhere in capture.json", rw.Name)
			}
		}
	})
	t.Run("a row saves what it loaded, from the field it loaded into", func(t *testing.T) {
		for _, rw := range limitRows(settings) {
			var r Run
			if err := rw.load(&r, rw.Default); err != nil {
				t.Fatal(err)
			}
			want := rw.Default
			switch rw.Type {
			case "duration":
				d, _ := time.ParseDuration(rw.Default)
				want = d.String()
			case "bytes":
				n, _ := parseSize(rw.Default)
				want = strconv.FormatInt(n, 10)
			}
			if got := rw.save(&r); got != want {
				t.Errorf("%s saves %q after reading %q, want %q", rw.Name, got, rw.Default, want)
			}
		}
	})
	t.Run("only a limit can be raised on a resume, and some limit can", func(t *testing.T) {
		if faults := raisedFaults(settings); len(faults) > 0 {
			t.Error(faults)
		}
		auth := slices.IndexFunc(settings, func(rw row) bool { return rw.Name == "auth" })
		odd := slices.Clone(settings)
		odd[auth] = odd[auth].resumeAs(resumeRaised)
		for name, c := range map[string]struct {
			rows []row
			want string
		}{
			"auth raised": {odd, "auth is raised on a resume but is no limit"},
			"no table":    {nil, "no setting is raised on a resume"},
		} {
			if faults := raisedFaults(c.rows); !slices.Contains(faults, c.want) {
				t.Errorf("%s: faults %q, want %q", name, faults, c.want)
			}
		}
	})
	t.Run("a setting's name, flag and journal key are unique", func(t *testing.T) {
		names, keys := map[string]bool{}, map[string]bool{}
		for _, rw := range settings {
			if names[rw.Name] || rw.key != "" && keys[rw.key] {
				t.Errorf("%s repeats a name or a journal key", rw.Name)
			}
			names[rw.Name], keys[rw.key] = true, true
		}
	})
	t.Run("a setting is found by its name alone", func(t *testing.T) {
		if rw, ok := rowOf("max-runtime"); !ok || rw.Name != "max-runtime" || rw.resume != resumeRaised {
			t.Errorf("max-runtime is found as %q, %v", rw.Name, ok)
		}
		if rw, ok := rowOf("verbosity"); ok {
			t.Errorf("a setting capture has not is found as %q", rw.Name)
		}
	})
}

func TestResumeRefusesASettingItHasNoRowFor(t *testing.T) {
	refused := func(name string) bool {
		_, err := reopened(config.Effective{name: {Val: "3", From: "flag"}}, profile.Table{}, t.TempDir(),
			false)
		var e *exit.Error
		return errors.As(err, &e) && e.Kind == exit.Usage &&
			strings.Contains(err.Error(), "--"+name+" cannot be given with --resume")
	}
	if !refused("verbosity") {
		t.Error("a flag capture has no setting for is taken with --resume")
	}
	if refused("roost") {
		t.Error("--roost, which a resume takes afresh, is refused")
	}
}
