// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import "strings"

// Namespace is the namespace of an @odata.type, with or without its leading #: the part before the first dot of
// #Namespace.vX_Y_Z.Name, or of #Namespace.Name for a collection.
func Namespace(s string) string {
	ns, _, _ := strings.Cut(strings.TrimPrefix(s, "#"), ".")
	return ns
}

// TypeNamespace is the type namespace a body's @odata.type names, or "" where it names none or more than one, or is no text.
func TypeNamespace(body []byte) string {
	f, err := Fields(body, "/@odata.type")
	t := f["/@odata.type"]
	if err != nil || t.Count != 1 || !t.IsText {
		return ""
	}
	return Namespace(t.Text)
}
