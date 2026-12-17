// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"regexp"
	"slices"
	"strings"
)

// maxPlace is the most bytes of a path or of a pointer.
const maxPlace = 512

var (
	pathForm    = regexp.MustCompile(`^(/redfish/v1|\{system\}|\{manager\})(/[A-Za-z0-9._~%!$&'()*+,;=:@-]+)*$`)
	pointerForm = regexp.MustCompile(`^(/([^~/]|~[01])+)+$`)
)

// IsPath says whether p is a path that a roost may name a resource by: absolute under the service root, or under the system or
// the manager.
func IsPath(p string) bool {
	segments := strings.Split(p, "/")
	return len(p) <= maxPlace && pathForm.MatchString(p) && !slices.Contains(segments, "..") && !slices.Contains(segments, ".")
}

// IsPointer says whether p is a JSON Pointer to one property, below the body's root.
func IsPointer(p string) bool { return len(p) <= maxPlace && pointerForm.MatchString(p) }

// IsPlace says whether at is a place, `<path>#<pointer>`, whose path is absolute.
func IsPlace(at string) bool {
	path, pointer, _ := strings.Cut(at, "#")
	return strings.HasPrefix(path, "/") && IsPath(path) && IsPointer(pointer)
}
