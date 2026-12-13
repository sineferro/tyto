// SPDX-License-Identifier: BSD-3-Clause

package errobj_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/roost/errobj"
)

// The message PropertyValueNotInList takes two arguments: the value, then the property.
const (
	notInList = "PropertyValueNotInList"
	pre       = "The value '"
	mid       = "' for the property '"
	post      = "' is not in the list of acceptable values."
)

func expanded() *roost.Expanded {
	return &roost.Expanded{Oracle: &roost.Oracle{ErrorCodes: roost.ErrorCodes{Code: "B.1.", MessageID: "B.1.",
		Message: "failed"}}}
}

type object struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Info    []struct {
			MessageID   string   `json:"MessageId"`
			Message     string   `json:"Message"`
			MessageArgs []string `json:"MessageArgs"`
		} `json:"@Message.ExtendedInfo"`
	} `json:"error"`
}

func decode(t testing.TB, b []byte) object {
	t.Helper()
	var o object
	if err := json.Unmarshal(b, &o); err != nil || len(o.Error.Info) != 1 {
		t.Fatalf("error object %q: %v, want one extended entry", b, err)
	}
	return o
}

// TestSubstitutesInOnePass pins that an argument holding a placeholder is carried as written.
func TestSubstitutesInOnePass(t *testing.T) {
	for _, c := range []struct {
		what string
		args []string
		want string
	}{
		{"an argument holding the next placeholder", []string{"%2", "Prop"}, pre + "%2" + mid + "Prop" + post},
		{"an argument holding its own placeholder", []string{"%1", "Prop"}, pre + "%1" + mid + "Prop" + post},
		{"plain arguments", []string{"x", "Prop"}, pre + "x" + mid + "Prop" + post},
		{"the path asked for", []string{"${path}", "%1"}, pre + "/p" + mid + "%1" + post},
	} {
		b, err := errobj.Of(expanded(), msg(notInList, c.args...), "/p")
		if err != nil {
			t.Fatal(err)
		}
		info := decode(t, b).Error.Info[0]
		if info.Message != c.want {
			t.Errorf("%s: message %q, want %q", c.what, info.Message, c.want)
		}
		want := []string{strings.ReplaceAll(c.args[0], "${path}", "/p"), c.args[1]}
		if !slices.Equal(info.MessageArgs, want) {
			t.Errorf("%s: arguments %q, want %q", c.what, info.MessageArgs, want)
		}
	}
}

// msg is an error object of the code GeneralError, the message and its arguments.
func msg(id string, args ...string) *roost.ErrorObject {
	return &roost.ErrorObject{Code: "GeneralError", MessageID: id, Args: args}
}

func TestEnvelope(t *testing.T) {
	b, err := errobj.Of(expanded(), msg(notInList, "v", "p"), "/p")
	if err != nil {
		t.Fatal(err)
	}
	o := decode(t, b)
	if o.Error.Code != "B.1.GeneralError" || o.Error.Message != "failed" || o.Error.Info[0].MessageID != "B.1."+notInList {
		t.Errorf("the object is %s", b)
	}
}

func TestRefusals(t *testing.T) {
	if _, err := errobj.Of(expanded(), &roost.ErrorObject{Code: "GeneralError"}, "/p"); !errors.Is(err, errobj.ErrNoCode) {
		t.Errorf("an error with no message = %v, want ErrNoCode", err)
	}
	if _, err := errobj.Of(expanded(), &roost.ErrorObject{MessageID: "GeneralError"}, "/p"); !errors.Is(err, errobj.ErrNoCode) {
		t.Errorf("an error with no code = %v, want ErrNoCode", err)
	}
	_, err := errobj.Of(expanded(), msg("NoSuchMessage"), "/p")
	if !errors.Is(err, errobj.ErrNoMessage) {
		t.Errorf("an unknown message = %v, want ErrNoMessage", err)
	}
	if _, err := errobj.Of(expanded(), msg("GeneralError"), "/p"); err != nil {
		t.Errorf("a message of no arguments = %v, want it built", err)
	}
}

// FuzzOf holds the oracle to its word: whatever the arguments, the object is JSON of one extended entry that carries
// them as given, and a message that is the registry's text with each argument written once.
func FuzzOf(f *testing.F) {
	for _, seed := range []string{"x", "%2", "%1", "${path}", "%1%2", "", "a%", "%99", "%%1"} {
		f.Add(seed, "Prop")
		f.Add("v", seed)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if !utf8.ValidString(a) || !utf8.ValidString(b) {
			return // text that is no UTF-8 is not what a file holds
		}
		out, err := errobj.Of(expanded(), msg(notInList, a, b), "/p")
		if err != nil {
			t.Fatal(err)
		}
		wantA, wantB := strings.ReplaceAll(a, "${path}", "/p"), strings.ReplaceAll(b, "${path}", "/p")
		info := decode(t, out).Error.Info[0]
		if !slices.Equal(info.MessageArgs, []string{wantA, wantB}) {
			t.Fatalf("arguments %q, want %q", info.MessageArgs, []string{wantA, wantB})
		}
		if want := pre + wantA + mid + wantB + post; info.Message != want {
			t.Fatalf("message %q, want %q", info.Message, want)
		}
	})
}
