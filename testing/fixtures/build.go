// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/testing/build"
)

const (
	serviceRoot  = "/redfish/v1"
	metadata     = serviceRoot + "/$metadata"
	sessionsPath = serviceRoot + "/SessionService/Sessions"
	gap          = 250 * time.Millisecond
)

var member = regexp.MustCompile(`^/Members/[0-9]+/@odata\.id$`)

// emit writes the answered build as a capture directory, which names platform.
func (b *builder) emit(pl *plan, out string, form Form, platform string) (Manifest, error) {
	if form == CrawlDir {
		if err := Crawl(out, b.crawlRecords(), b.now, b.capture.Family, ""); err != nil {
			return nil, err
		}
		strs, err := dirStrings(out)
		if err == nil {
			var m Manifest
			if m, err = pl.manifest(strs, false); err == nil {
				return m, nil
			}
		}
		return nil, errors.Join(err, os.RemoveAll(out))
	}
	dir, err := atrest.Open("", out, "fixtures", b.now)
	if err != nil {
		return nil, err
	}
	if err = b.captureDir(pl, dir, platform, form == CaptureDirPasses); err == nil {
		var strs []held
		if strs, err = dirStrings(dir.Path); err == nil {
			var m Manifest
			if m, err = pl.manifest(strs, false); err == nil {
				return m, nil
			}
		}
	}
	return nil, errors.Join(err, os.RemoveAll(dir.Path))
}

// openInput opens the mockup, refusing it when it is, or sits near, raw data. The marker check
// below it runs through the opened directory, so what is read is what was checked.
func openInput(mockup string) (*os.Root, error) {
	abs, err := filepath.Abs(mockup)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	for _, element := range strings.Split(real, string(filepath.Separator)) {
		if element == "captures" {
			return nil, fmt.Errorf("fixtures: %s is under %s, which holds real data", mockup, element)
		}
	}
	ignored, err := gitIgnores(real)
	if err != nil {
		return nil, fmt.Errorf("fixtures: %s cannot be checked against git", mockup)
	}
	if ignored {
		return nil, fmt.Errorf("fixtures: %s is ignored by git, so it may hold real data", mockup)
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, err
	}
	marked, err := marker.Present(root.FS())
	if err == nil && !marked {
		marked, err = marker.Above(real)
	}
	if err == nil && marked {
		err = fmt.Errorf("fixtures: %s has an %s marker at, below or above it", mockup, marker.Name)
	}
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return root, nil
}

// gitIgnores reports whether git ignores the directory dir, which is resolved. A directory outside any work tree is not
// ignored. Where git cannot answer inside a work tree, or does not run, the answer is an error, so the check fails closed.
func gitIgnores(dir string) (bool, error) {
	//nolint:gosec // a fixed command, its one argument the directory the mockup resolved to
	err := exec.Command("git", "-C", dir, "check-ignore", "-q", "--", ".").Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case !errors.As(err, &exit):
		return false, err
	case exit.ExitCode() == 1:
		return false, nil
	}
	//nolint:gosec // as above
	if exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree").Run() == nil {
		return false, err
	}
	return false, nil
}

// readMockup maps each resource path to its file's bytes: every directory's index.json, and
// $metadata's index.xml.
func readMockup(root *os.Root) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		parent := path.Dir(p)
		if e.IsDir() || e.Name() != "index.json" && (e.Name() != "index.xml" || parent != "$metadata") {
			return nil
		}
		name := serviceRoot
		if parent != "." {
			name += "/" + parent
		}
		files[name], err = root.ReadFile(p)
		return err
	})
	return files, err
}

// record is one answered request, headers in wire order.
type record struct {
	path    string
	status  int
	headers [][2]string
	body    []byte
	links   []redfish.Link // those of a JSON body served 200
	empty   bool           // its top-level Members is an empty array
	kind    string         // its top-level @odata.type
	count   *int           // its Members@odata.count
}

type builder struct {
	pass2Changes int      // the changes the second pass keeps per resource
	planted      []string // the planted values, whose member names mark the link the second pass changes
	seed         uint64
	now          time.Time
	files        map[string][]byte
	resources    []record
	failures     []record
	headers      []Header // planted edits, by the planted path
	tree         *build.Tree
	capture      capdir.Capture
	own          []string // what the builder writes of its own, which no planted notation may be in
}

// sum is the seeded value of a field of a path, which no other path or field moves.
func (b *builder) sum(p, field string) [sha256.Size]byte {
	return sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%s", b.seed, p, field))
}

func (b *builder) draw(p, field string) int {
	sum := b.sum(p, field)
	return int(binary.BigEndian.Uint16(sum[:2]))
}

func (b *builder) hex(p, field string, digits int) string {
	sum := b.sum(p, field)
	return hex.EncodeToString(sum[:])[:digits]
}

func (b *builder) date(p string) string {
	return b.now.Add(-time.Duration(b.draw(p, "Date")%3600) * time.Second).Format(http.TimeFormat)
}

// failing is a response with the failures' headers.
func (b *builder) failing(p string, status int, contentType string, body []byte) record {
	h := [][2]string{{"Date", b.date(p)}}
	if contentType != "" {
		h = append(h, [2]string{"Content-Type", contentType})
	}
	h = append(h, [2]string{"Content-Length", strconv.Itoa(len(body))})
	return record{path: p, status: status, headers: h, body: body}
}

func (b *builder) native(p string, body []byte) record {
	contentType := "application/json;charset=utf-8"
	if p == metadata {
		contentType = "application/xml"
	}
	return record{path: p, status: http.StatusOK, body: body, headers: [][2]string{
		{"Date", b.date(p)}, {"Content-Type", contentType}, {"Content-Length", strconv.Itoa(len(body))},
		{"ETag", `"` + b.hex(p, "ETag", 24) + `"`}, {"Link", "</redfish/v1/$metadata>; rel=describedby"},
		{"Allow", "GET, HEAD"}, {"OData-Version", "4.0"}, {"Cache-Control", "no-store"}, {"Vary", "Accept"},
	}}
}

func (b *builder) relayed(p string, body []byte) record {
	return record{path: p, status: http.StatusOK, body: body, headers: [][2]string{
		{"Date", b.date(p)}, {"Content-Type", "application/json"}, {"Content-Length", strconv.Itoa(len(body))},
		{"ETag", `"` + b.hex(p, "ETag", 10) + `"`},
		{"Allow", "GET, PATCH"}, {"Allow", "GET, PATCH"}, {"Cache-Control", "no-store"},
	}}
}

const deadSession = `{"error": {"code": "Base.1.12.ResourceNotFound", "message": "The requested resource was not found."}}`

var scripted = []struct {
	path        string
	status      int
	contentType string
	body        string
}{
	{"/Fabrics/Fabric_0", http.StatusNotFound, "text/html",
		"<html><head><title>404 Not Found</title></head><body><h1>404 Not Found</h1></body></html>\n"},
	{"/CompositionService/Retired", http.StatusNotFound, "", ""},
	{"/PowerEquipment/PowerShelves/1", http.StatusNotFound, "text/plain", "Not Found"},
	{"/Systems/Partial", http.StatusInternalServerError, "application/json",
		`{"@odata.id": "/redfish/v1/Systems/Partial", "Id": "Partial", ` +
			`"error": {"code": "Base.1.12.InternalError", "message": "The service failed while building this resource."}}`},
	{"/Chassis/NotReady", http.StatusServiceUnavailable, "application/json",
		`{"error": {"code": "Base.1.12.ServiceNotReady", "message": "The service is not ready."}}`},
}

// answer fills in the resources, in path order, and the scripted failures. It parses every JSON
// body it serves, so a body that is not JSON is refused before anything is written.
func (b *builder) answer() error {
	sessions, ok := b.files[sessionsPath]
	if !ok {
		return errors.New("fixtures: the mockup has no session collection")
	}
	links, err := redfish.Links(sessions)
	if err != nil {
		return fmt.Errorf("fixtures: %s: %w", sessionsPath, err)
	}
	var dead []string
	for _, l := range links {
		if member.MatchString(l.Pointer) {
			dead = append(dead, redfish.ParseRef(l.Raw).Key)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(b.files)) {
		body := b.files[p]
		var r record
		switch {
		case slices.Contains(dead, p):
			r = b.failing(p, http.StatusNotFound, "application/json;charset=utf-8", []byte(deadSession))
			b.own = append(b.own, deadSession)
		case p == metadata:
			r = b.native(p, body)
		default:
			r = b.native(p, body)
			if slices.Contains(strings.Split(p, "/"), "Sensors") {
				r = b.relayed(p, body)
			}
			doc, err := redfish.Parse(body, math.MaxInt, math.MaxInt64)
			if err != nil {
				return fmt.Errorf("fixtures: %s: %w", p, err)
			}
			r.links, r.empty, r.kind, r.count = doc.Links, doc.EmptyMembers, doc.Type, doc.Count
		}
		b.ownHeaders(r.headers)
		for _, h := range b.headers {
			if h.Path == p {
				r.headers = givenHeaders(r.headers, h)
			}
		}
		b.resources = append(b.resources, r)
	}
	for _, f := range scripted {
		r := b.failing(serviceRoot+f.path, f.status, f.contentType, []byte(f.body))
		b.own = append(b.own, r.path, f.body)
		b.ownHeaders(r.headers)
		b.failures = append(b.failures, r)
	}
	return nil
}

func (b *builder) ownHeaders(headers [][2]string) {
	for _, h := range headers {
		b.own = append(b.own, h[0], h[1])
	}
}

// timing is seeded; only the first request pays for the connection.
func (b *builder) timing(p string, first bool) capdir.Timing { return b.timingAs(p, "", first) }

// timingAs is timing drawn from the fields named with prefix.
func (b *builder) timingAs(p, prefix string, first bool) capdir.Timing {
	span := func(field string, n int) int { return 1 + b.draw(p, prefix+field)%n }
	t := capdir.Timing{TTFB: 10 + span("ttfb", 90)}
	if first {
		t.DNS, t.Connect, t.TLS = span("dns", 20), span("connect", 20), span("tls", 30)
	}
	t.Total = t.DNS + t.Connect + t.TLS + t.TTFB + span("total", 50)
	return t
}
