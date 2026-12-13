// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/wire"
)

const (
	rootPath    = "/redfish/v1"
	versionBody = `{"v1": "/redfish/v1/"}`
)

// serveTree answers a request from a DMTF mockup directory. The query is ignored. A nil
// root is a script with no tree.
func serveTree(root *os.Root, method, target string) *wire.Response {
	p, _ := splitTarget(target)
	body, contentType, ok := treeResource(root, trimSlash(p))
	if !ok {
		return plain(404)
	}
	if method != "GET" && method != "HEAD" {
		return plain(405, wire.Header{Name: "Allow", Value: "GET, HEAD"})
	}
	return resource(200, contentType, body)
}

func resource(status int, contentType string, body []byte) *wire.Response {
	return &wire.Response{Status: status, Reason: http.StatusText(status), Body: body, Headers: []wire.Header{
		{Name: "Content-Type", Value: contentType},
		{Name: "Content-Length", Value: strconv.Itoa(len(body))},
	}}
}

func trimSlash(p string) string {
	if len(p) > 1 {
		return strings.TrimSuffix(p, "/")
	}
	return p
}

// treeResource reads through root, so neither ".." nor a symlink reaches outside the tree.
func treeResource(root *os.Root, p string) ([]byte, string, bool) {
	if root == nil {
		return nil, "", false
	}
	if p == "/redfish" {
		return []byte(versionBody), "application/json", true
	}
	rel, ok := strings.CutPrefix(p, rootPath)
	if !ok || (rel != "" && rel[0] != '/') {
		return nil, "", false
	}
	name, contentType := strings.TrimPrefix(rel+"/index.json", "/"), "application/json"
	if rel == "/$metadata" {
		name, contentType = "$metadata/index.xml", "application/xml"
	}
	if !fs.ValidPath(name) {
		return nil, "", false
	}
	body, err := root.ReadFile(name)
	if err != nil {
		// Not only ErrNotExist: a file where a directory should be, or a name too long, is a miss too.
		return nil, "", false
	}
	return body, contentType, true
}

// plain is a bodiless answer of the stub's own: refusals and tree misses carry no tree content.
func plain(status int, extra ...wire.Header) *wire.Response {
	return &wire.Response{Status: status, Reason: http.StatusText(status),
		Headers: append(extra, wire.Header{Name: "Content-Length", Value: "0"})}
}
