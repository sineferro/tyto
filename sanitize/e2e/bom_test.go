// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

const mark = "\xef\xbb\xbf"

// A JSON body led by a byte-order mark is read as JSON, so the rules see it, and is written with its mark.
func TestBOMBody(t *testing.T) {
	const serial, host = "QX7Z00K4", "nodeqz-17"
	doc := `{"SerialNumber": "` + serial + `", "HostName": "` + host + `"}`
	body := func(t *testing.T, in string, hdr ...[2]string) ([]byte, ran, string) {
		t.Helper()
		out, r := sanitized(t, small(t, nil, served{sys, in, append([][2]string{{"Content-Type", "application/json"}}, hdr...)}),
			testKey)
		return bodyFor(t, out, sys), r, out
	}
	plain, _, _ := body(t, doc)
	t.Run("a BOM-led body is swept as its BOM-less twin is and keeps its mark", func(t *testing.T) {
		got, r, out := body(t, mark+doc)
		if r.code != 0 || len(remaining(t, out, r, serial, host)) > 0 {
			t.Errorf("exit %d, left %q", r.code, remaining(t, out, r, serial, host))
		}
		if !bytes.Equal(got, append([]byte(mark), plain...)) {
			t.Errorf("got %q, want the mark then %q", got, plain)
		}
	})
	t.Run("a body without a mark gains none", func(t *testing.T) {
		if bytes.HasPrefix(plain, []byte(mark)) || !bytes.HasPrefix(plain, []byte("{")) {
			t.Errorf("got %q", plain)
		}
	})
	t.Run("a gzip body is decoded, swept and coded again with its mark inside", func(t *testing.T) {
		gz := gzipped(t, []byte(mark+doc), "")
		got, r, out := body(t, string(gz), [2]string{"Content-Encoding", "gzip"})
		zr, err := gzip.NewReader(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		dec, _ := io.ReadAll(zr)
		if r.code != 0 || !bytes.Equal(dec, append([]byte(mark), plain...)) {
			t.Errorf("exit %d, decoded %q (left %q)", r.code, dec, remaining(t, out, r, serial, host))
		}
	})
	t.Run("a body of only a mark is an empty body", func(t *testing.T) {
		got, r, _ := body(t, mark)
		if r.code != 0 || string(got) != mark {
			t.Errorf("exit %d, got %q", r.code, got)
		}
	})
	for name, in := range map[string]string{"a mark before text": mark + "serial " + serial, "a doubled mark": mark + mark + doc,
		"a mark cut short": "\xef\xbb" + doc} {
		t.Run(name+" is not JSON", func(t *testing.T) {
			_, r, out := body(t, in)
			d := openCapture(t, out)
			if r.code != 1 || !noticed(reportOf(t, out), d.Requests[lineOf(t, d, sys)].Body.File, "not-json") {
				t.Errorf("exit %d, no not-json notice", r.code)
			}
		})
	}
}

// A login body led by a mark has its password noted and blanked, wherever the login is posted.
func TestBOMLogin(t *testing.T) {
	const pw = "Sup3rS3cretPw99"
	login := `{"UserName": "root", "Password": "` + pw + `"}`
	echo := get("/redfish/v1/Echo", 200, jsonType, `{"A": "`+pw+`"}`)
	for name, url := range map[string]string{"off the session path": accountsURL, "on the session path": sessionsURL} {
		t.Run(name, func(t *testing.T) {
			for _, lead := range []string{"", mark} {
				_, out, _ := handled(t, []handLine{sent("POST", url, jsonType, lead+login, 201, jsonType, `{}`), echo})
				nowhere(t, out, []string{pw})
				req := string(readFile(t, filepath.Join(out, "bodies/1.req")))
				if !strings.HasPrefix(req, lead+`{"UserName"`) || !strings.Contains(req, redaction(len(pw))) {
					t.Errorf("lead %q: the login is %q", lead, req)
				}
				if doc := jsonOf(t, answerAt(t, out, 2)); doc["A"] != redaction(len(pw)) {
					t.Errorf("lead %q: the echo is %v", lead, doc["A"])
				}
			}
		})
	}
	t.Run("a multipart JSON part led by a mark", func(t *testing.T) {
		part := "--b\r\nContent-Disposition: form-data; name=\"Params\"\r\nContent-Type: application/json\r\n\r\n" +
			mark + login + "\r\n--b--\r\n"
		_, out, _ := handled(t, []handLine{sent("POST", accountsURL, "multipart/form-data; boundary=b", part, 400, "", ""), echo})
		nowhere(t, out, []string{pw})
	})
	t.Run("a mark cut short is not JSON and is read as text", func(t *testing.T) {
		_, out, _ := handled(t, []handLine{sent("POST", accountsURL, jsonType, "\xef\xbb"+login, 201, jsonType, `{}`), echo})
		if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); strings.HasPrefix(got, "\xef\xbb{") {
			t.Errorf("the login is %q, want it read as text and swept whole", got)
		}
	})
}

// What a BOM-led body teaches the first pass is kept: a version it names stays in the prose of other bodies.
func TestBOMFirstPass(t *testing.T) {
	const ver = "10.20.30.40"
	note := `{"Note": "running ` + ver + ` here"}`
	got := func(lead string) string {
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, lead+`{"FirmwareVersion": "`+ver+`"}`), jsonAt(sys+"/n", note)), testKey)
		return string(bodyFor(t, out, sys+"/n"))
	}
	if plain, marked := got(""), got(mark); marked != plain || !strings.Contains(plain, ver) {
		t.Errorf("the note is %q after a marked body and %q after a plain one", marked, plain)
	}
}
