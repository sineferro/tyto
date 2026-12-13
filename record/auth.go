// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"path"
	"strings"

	"github.com/sineferro/tyto/internal/wire"
)

const sessionsPath = "/redfish/v1/SessionService/Sessions"

// isCreate says whether a request is a session create: a POST to the sessions path, whatever its query, trailing
// slash, empty or dot segments.
func isCreate(method, rawPath string) bool {
	p, _, _ := strings.Cut(rawPath, "?")
	return method == "POST" && path.Clean(p) == sessionsPath
}

// credentialed says whether a request carries credentials: it creates a session or has an Authorization header.
func credentialed(method, rawPath string, headers []wire.Header) bool {
	_, auth := wire.Get(headers, "Authorization")
	return auth || isCreate(method, rawPath)
}

// limited says whether the run has stopped forwarding credentials.
func (s *server) limited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authLimit
}

// countRefusal counts an answer that refuses a login: a 401 to a session create or to a request with an
// Authorization header and no token, which a lapsed session may have sent.
func (s *server) countRefusal(req *wire.Request, rawPath string, status int) {
	if status != 401 {
		return
	}
	_, auth := wire.Get(req.Headers, "Authorization")
	_, token := wire.Get(req.Headers, "X-Auth-Token")
	if isCreate(req.Method, rawPath) || auth && !token {
		s.refusedLogin()
	}
}

func (s *server) refusedLogin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authFails++; s.authFails >= s.maxAuth {
		s.authLimit = true
	}
}
