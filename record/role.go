// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/redfish"
)

// AccountsPath is the collection the role read starts from.
const AccountsPath = "/redfish/v1/AccountService/Accounts"

// isMember says whether link names one member directly under AccountsPath: one segment of unreserved characters,
// nothing before or after it.
func isMember(link string) bool {
	rest, ok := strings.CutPrefix(link, AccountsPath+"/")
	if !ok || rest == "" || rest == "." || rest == ".." {
		return false
	}
	for i := range len(rest) {
		if !unreserved(rest[i]) {
			return false
		}
	}
	return true
}

// unreserved says whether c is a character a URI never escapes.
func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0
}

// topLevel reads an answer's body, at most MaxRoleBody bytes of it, as one JSON object and returns its members,
// matched by exact key; ok is false when the body is over the cap or is not an object.
func topLevel(r io.Reader) (obj map[string]json.RawMessage, ok bool) {
	body, err := io.ReadAll(io.LimitReader(r, MaxRoleBody+1))
	if err != nil || len(body) > MaxRoleBody {
		return nil, false
	}
	if redfish.Strict(body, MaxRoleBody, &obj) != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

// AccountMembers reads an Accounts collection answer as it streams, at most MaxRoleBody bytes of it, and returns
// the links of its members isMember takes, at most MaxRoleMembers of them; ok is false when the answer is over
// its cap or has no Members array.
func AccountMembers(r io.Reader) (links []string, ok bool) {
	obj, ok := topLevel(r)
	if !ok {
		return nil, false
	}
	raw := bytes.TrimSpace(obj["Members"])
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var members []json.RawMessage
	if redfish.Strict(raw, len(raw), &members) != nil {
		return nil, false
	}
	for _, m := range members {
		var member struct {
			ID string `json:"@odata.id"`
		}
		if redfish.Strict(m, len(m), &member) != nil || !isMember(member.ID) {
			continue
		}
		if links = append(links, member.ID); len(links) == MaxRoleMembers {
			break
		}
	}
	return links, true
}

// AccountRole reads one account's answer as it streams, at most MaxRoleBody bytes of it, and says whether its
// UserName is user; role is then its RoleId, or the unknown role when that is not a string of at most 64 bytes.
func AccountRole(r io.Reader, user string) (role string, match bool) {
	obj, ok := topLevel(r)
	if !ok {
		return "", false
	}
	var name string
	if redfish.Strict(obj["UserName"], len(obj["UserName"]), &name) != nil || name != user {
		return "", false
	}
	if redfish.Strict(obj["RoleId"], len(obj["RoleId"]), &role) != nil || !trace.ValidRole(role) {
		return trace.RoleUnknown, true
	}
	return role, true
}

// isRelay says whether a request of method to target, on a run listening at own, asks the run to reach somewhere
// other than its upstream.
func isRelay(method, target, own string) bool {
	switch {
	case method == "CONNECT":
		return true
	case strings.HasPrefix(target, "/"), method == "OPTIONS" && target == "*":
		return false
	}
	rest, ok := cutScheme(target)
	if !ok {
		return true
	}
	after, mine := strings.CutPrefix(rest, own)
	return !mine || after != "" && after[0] != '/' && after[0] != '?'
}

// ownPath is the path of a request target, less its query, that isRelay has passed: an absolute form naming the
// run, own, is judged as the path after its authority, "/" when there is none.
func ownPath(target, own string) string {
	rest, ok := cutScheme(target)
	if !ok {
		return target
	}
	rest, ok = strings.CutPrefix(rest, own)
	switch {
	case !ok:
		return target
	case rest == "":
		return "/"
	}
	return rest
}

// cutScheme is target without a leading https://, in any case.
func cutScheme(target string) (string, bool) {
	const scheme = "https://"
	if len(target) < len(scheme) || !strings.EqualFold(target[:len(scheme)], scheme) {
		return "", false
	}
	return target[len(scheme):], true
}
