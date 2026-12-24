// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import (
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
)

// StandardSessions is the session collection every service keeps.
const StandardSessions = "/redfish/v1/SessionService/Sessions"

// maxSessions is the longest session collection path a service root may name.
const maxSessions = 1024

// NamedSessions is the session collection the service root body root names apart from the standard one: the one
// string its Links.Sessions gives as @odata.id, at most maxSessions bytes, naming a path below /redfish/v1/ with no
// query or fragment, which answered names answered 2xx, in that form or slashed, as a SessionCollection. answered
// gives the body of a path answered 2xx; it reports false for any other.
func NamedSessions(root []byte, answered func(path string) ([]byte, bool)) (string, bool) {
	named, ok := text(root, "/Links/Sessions/@odata.id")
	if !ok || len(named) > maxSessions {
		return "", false
	}
	ref := redfish.ParseRef(named)
	if ref.External || ref.Fragment || strings.Contains(ref.Key, "?") || !strings.HasPrefix(ref.Key, "/redfish/v1/") {
		return "", false
	}
	body, ok := answered(ref.Key)
	if !ok {
		body, ok = answered(ref.Key + "/")
	}
	if !ok {
		return "", false
	}
	typ, ok := text(body, "/@odata.type")
	if !ok || !strings.HasPrefix(typ, "#SessionCollection.") {
		return "", false
	}
	return ref.Key, true
}

// text is the one string body gives at pointer.
func text(body []byte, pointer string) (string, bool) {
	f, err := Fields(body, pointer)
	v := f[pointer]
	return v.Text, err == nil && v.Count == 1 && v.IsText
}
