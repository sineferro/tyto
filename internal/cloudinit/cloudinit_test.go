// SPDX-License-Identifier: BSD-3-Clause

package cloudinit

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

const secret = "hunter2"

var unit = Machine{ID: "6f1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f", Name: "node-7",
	Place: map[string]json.RawMessage{"rack": json.RawMessage(`"R 2"`), "slot": json.RawMessage("9")},
	MACs:  []string{"02:00:5e:00:10:01", "02:00:5e:00:10:02"}}

// lay writes files, by their paths, into a new directory.
func lay(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func start(t *testing.T, own, shared string) *Service {
	t.Helper()
	s, err := New(unit, own, shared)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ask(h http.Handler, method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSeed(t *testing.T) {
	own := lay(t, map[string]string{"user_data": "own user", "files/both.deb": "own package", "files/dir/x": "x"})
	shared := lay(t, map[string]string{"user_data": "shared user", "vendor_data.json": `"shared vendor"`,
		"files/both.deb": "shared package", "files/shared.deb": "0123456789", "notes": secret})
	s := start(t, own, shared)
	for _, c := range []struct {
		path string
		code int
		body string
	}{
		{"/openstack", 200, "latest\n"},
		{"/openstack/", 200, "latest\n"},
		{"/openstack/latest/user_data", 200, "own user"},
		{"/openstack/latest/vendor_data.json", 200, `"shared vendor"`},
		{"/openstack/latest/network_data.json", 404, ""},
		{"/openstack/latest/vendor_data2.json", 404, ""},
		{"/openstack/latest/notes", 404, ""},
		{"/latest/meta-data/", 200, ""},
		{"/files/both.deb", 200, "own package"},
		{"/files/shared.deb", 200, "0123456789"},
		{"/files/dir/x", 200, "x"},
		{"/files/none", 404, ""},
		{"/files/dir", 404, ""},
		{"/files/", 404, ""},
		{"/files/%2e%2e/notes", 404, ""},
		{"/files/..%2fnotes", 404, ""},
	} {
		w := ask(s, "GET", c.path, "")
		if w.Code != c.code || c.code == 200 && w.Body.String() != c.body || strings.Contains(w.Body.String(), secret) {
			t.Errorf("GET %s: %d %q, want %d %q", c.path, w.Code, w.Body, c.code, c.body)
		}
	}
	if w := ask(s, "GET", "/files/shared.deb", "", "Range", "bytes=3-5"); w.Code != 206 || w.Body.String() != "345" ||
		w.Header().Get("Content-Range") != "bytes 3-5/10" {
		t.Errorf("a range: %d %q %v", w.Code, w.Body, w.Header())
	}
	if w := ask(s, "HEAD", "/files/shared.deb", ""); w.Code != 200 || w.Header().Get("Content-Length") != "10" {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
}

func TestMetadata(t *testing.T) {
	dir := lay(t, map[string]string{"user_data": "u"})
	var got map[string]any
	w := ask(start(t, dir, ""), "GET", "/openstack/latest/meta_data.json", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"uuid": unit.ID, "name": unit.Name, "hostname": unit.Name,
		"place": map[string]any{"rack": "R 2", "slot": 9.0},
		"macs":  []any{unit.MACs[0], unit.MACs[1]}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("metadata %v, want %v", got, want)
	}
	s, err := New(Machine{ID: "i", Name: "n"}, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	// A template's default filter takes hold of a name that is missing in a place, and of no missing place.
	if b := ask(s, "GET", "/openstack/latest/meta_data.json", "").Body.String(); !strings.Contains(b, `"place":{}`) ||
		!strings.Contains(b, `"macs":[]`) {
		t.Errorf("metadata of a machine with no place and no card: %s", b)
	}
}

// A seed is refused before a guest starts on it, in words that hold none of it.
func TestNewRefuses(t *testing.T) {
	outside := lay(t, map[string]string{"user_data": secret})
	linked := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "user_data"), filepath.Join(linked, "user_data")); err != nil {
		t.Fatal(err)
	}
	dangling := t.TempDir()
	if err := os.Symlink("none", filepath.Join(dangling, "user_data")); err != nil {
		t.Fatal(err)
	}
	itself := filepath.Join(t.TempDir(), "node-7")
	if err := os.Symlink("none", itself); err != nil {
		t.Fatal(err)
	}
	piped := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(piped, "user_data"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := lay(t, map[string]string{"user_data": "u"})
	large := lay(t, map[string]string{"user_data": strings.Repeat(secret, maxSeed/len(secret)+1)})
	for name, c := range map[string]struct {
		own, shared string
		none        bool
	}{
		"no directory":        {"", "", true},
		"missing directories": {filepath.Join(good, "a"), filepath.Join(good, "b"), true},
		"files alone":         {lay(t, map[string]string{"files/a.deb": "a", "network_data.json": "{}"}), "", true},
		"too large":           {large, good, false},
		"vendor data":         {lay(t, map[string]string{"vendor_data.json": "#cloud-config " + secret}), good, false},
		"network data":        {lay(t, map[string]string{"network_data.json": "{" + secret}), good, false},
		"a link outside":      {linked, good, false},
		"a link to nothing":   {dangling, good, false},
		"itself such a link":  {itself, good, false},
		"a pipe":              {piped, good, false},
	} {
		s, err := New(unit, c.own, c.shared)
		if err == nil || s != nil || errors.Is(err, ErrNoSeed) != c.none || strings.Contains(err.Error(), secret) ||
			strings.Contains(err.Error(), outside) || !strings.Contains(err.Error(), "node-7") {
			t.Errorf("%s: %v, want no seed %v", name, err, c.none)
		}
	}
	for name, dir := range map[string]string{
		"user data":   good,
		"vendor data": lay(t, map[string]string{"vendor_data.json": "{}"}),
		"the most":    lay(t, map[string]string{"user_data": strings.Repeat("a", maxSeed)}),
	} {
		if _, err := New(unit, filepath.Join(good, "missing"), dir); err != nil {
			t.Errorf("%s, shared: %v", name, err)
		}
	}
}

func TestLinksStayInside(t *testing.T) {
	outside := lay(t, map[string]string{"x": secret})
	dir := lay(t, map[string]string{"user_data": "u", "files/v2.deb": "package"})
	for name, to := range map[string]string{"now.deb": "v2.deb", "out": filepath.Join(outside, "x"), "up": outside,
		"none.deb": "none", "gone": "none", "here": "."} {
		if err := os.Symlink(to, filepath.Join(dir, "files", name)); err != nil {
			t.Fatal(err)
		}
	}
	// What is not there is the shared directory's, and what is there and leads nowhere is not.
	s := start(t, dir, lay(t, map[string]string{"files/out": "shared", "files/none.deb": "shared", "files/gone/x": "shared",
		"files/here/x": "shared"}))
	for path, code := range map[string]int{"/files/now.deb": 200, "/files/out": 404, "/files/up/x": 404, "/files/none.deb": 404,
		"/files/gone/x": 404, "/files/here/x": 200} {
		if w := ask(s, "GET", path, ""); w.Code != code || strings.Contains(w.Body.String(), secret) {
			t.Errorf("GET %s: %d %q, want %d", path, w.Code, w.Body, code)
		}
	}
}

// cut is a body that ends before its time.
type cut struct{}

func (cut) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestWord(t *testing.T) {
	dir := lay(t, map[string]string{"user_data": "u"})
	s := start(t, dir, "")
	ask(s, "GET", "/openstack", "")
	ask(s, "GET", "/openstack/latest/network_data.json", "")
	if got := s.Word(); got != NotAsked {
		t.Errorf("of a guest that asked for nothing of the seed: %q", got)
	}
	if ask(s, "GET", "/finished", "").Code != 405 || ask(s, "POST", "/finished", strings.Repeat("a", maxPost+1)).Code != 400 {
		t.Error("a GET or an endless body was taken")
	}
	w := httptest.NewRecorder()
	if s.ServeHTTP(w, httptest.NewRequest("POST", "/failed", cut{})); w.Code != 400 {
		t.Errorf("a body cut short: %d", w.Code)
	}
	if got := s.Word(); got != NotAsked {
		t.Errorf("of no whole post: %q", got)
	}
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/openstack/latest/user_data", Taken},
		{"POST", "/finished", Finished},
		{"POST", "/failed", Failed},
		{"POST", "/finished", Failed},
		{"POST", "/succeeded", Succeeded},
		{"POST", "/finished", Succeeded},
		{"GET", "/files/none", Succeeded},
		{"GET", "/openstack/latest/meta_data.json", Taken}, // a new disk
		{"POST", "/succeeded", Succeeded},
	} {
		body := ""
		if c.method == "POST" {
			body = strings.Repeat(secret, maxPost/len(secret))
		}
		if w := ask(s, c.method, c.path, body); c.method == "POST" && w.Code != 200 {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
		if got := s.Word(); got != c.want {
			t.Errorf("after %s %s: %q, want %q", c.method, c.path, got, c.want)
		}
	}
}

// The example of the guide is a seed as it stands, and says how it went.
func TestExample(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "cloud-init", "user_data"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "## template: jinja\n#cloud-config\n") {
		t.Error("it is no template of cloud-config")
	}
	for _, word := range []string{Succeeded, Failed} {
		s := start(t, lay(t, map[string]string{"user_data": string(b)}), "")
		said := strings.ReplaceAll(string(b), "$said", word)
		for _, url := range regexp.MustCompile(`http://169\.254\.169\.254/[a-z./]*`).FindAllString(said, -1) {
			if w := ask(s, "POST", strings.TrimPrefix(url, "http://169.254.169.254"), ""); w.Code != 200 {
				t.Errorf("it asks for %s: %d", url, w.Code)
			}
		}
		if got := s.Word(); got != word {
			t.Errorf("it says %q, want %q", got, word)
		}
	}
}
