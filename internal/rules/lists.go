// SPDX-License-Identifier: BSD-3-Clause

package rules

import (
	_ "embed"
	"strings"
)

var (
	//go:embed files/public-hosts.txt
	publicHosts string
	//go:embed files/email-namespaces.txt
	emailNamespaces string
	//go:embed files/public-documents.txt
	publicDocuments string
)

var hosts, namespaces, documents = list(publicHosts), list(emailNamespaces), list(publicDocuments)

// list is the lines of a shipped file, but its comments.
func list(text string) map[string]bool {
	out := map[string]bool{}
	for l := range strings.SplitSeq(text, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			out[l] = true
		}
	}
	return out
}

// PublicHost says whether a URL's host is a public schema publisher's: an exact name, case aside.
func PublicHost(h string) bool { return hosts[strings.ToLower(h)] }

// PublicNamespace says whether an e-mail domain is a public namespace: an exact name, case aside.
func PublicNamespace(d string) bool { return namespaces[strings.ToLower(d)] }

// PublicDocument says whether a SHA-256 in lower-case hex is a known public document's.
func PublicDocument(sum string) bool { return documents[sum] }
