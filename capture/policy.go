// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
)

// withheld says whether a link skipped by rule makes its key one the crawl never requests, whatever else links to
// it. An upload URI is held so too, until a link that unwithholds names it.
func withheld(rule capdir.Rule) bool {
	return slices.Contains([]capdir.Rule{capdir.RuleAction, capdir.RuleSSE, capdir.RuleAttachment, capdir.RuleImage}, rule)
}

// kept says whether a link skipped by rule keeps its key from every probe and from the second pass.
func kept(rule capdir.Rule) bool { return withheld(rule) || rule == capdir.RuleUpload }

// unwithholds says whether l frees an upload URI it names to be fetched: an @odata.id, a member's among them,
// written as its key, so with no fragment and no trailing slash.
func unwithholds(l redfish.Link) bool {
	ref := redfish.ParseRef(l.Raw)
	return l.Rule == "" && strings.HasSuffix(l.Pointer, "/@odata.id") && !ref.External && ref.Key == l.Raw
}

// uncapped says whether key names a collection whose members no member cap holds, over all its pages: the seeds
// Registries and JsonSchemas.
func uncapped(key string) bool {
	return key == "/redfish/v1/Registries" || key == "/redfish/v1/JsonSchemas"
}

// logEntries says whether a collection, by its key or the @odata.type of its body, is a log's entries: a path
// .../LogServices/<one segment>/Entries, or a LogEntryCollection.
func logEntries(key, odataType string) bool {
	path, _, _ := strings.Cut(key, "?")
	seg := strings.Split(path, "/")
	n := len(seg)
	return n >= 3 && seg[n-3] == "LogServices" && seg[n-1] == "Entries" ||
		strings.HasPrefix(odataType, "#LogEntryCollection.")
}

// page says whether a link at pointer is a page of its body: a top-level nextLink.
func page(pointer string) bool {
	return pointer == "/Members@odata.nextLink" || pointer == "/@odata.nextLink"
}

// usableETag says whether v is an ETag the root-if-none-match probe may send back: at most 1 KiB of UTF-8 with no
// control byte.
func usableETag(v string) bool {
	return v != "" && len(v) <= 1<<10 && utf8.ValidString(v) && !strings.ContainsFunc(v, unicode.IsControl)
}
