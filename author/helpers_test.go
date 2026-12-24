// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
)

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	at := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// grow adds to the capture name of the roost at dir a read of target answered 200 with text as its JSON body, as a BMC that
// breaks strict JSON answers.
func grow(t *testing.T, dir, name, target, text string, headers ...[2]string) {
	t.Helper()
	at := filepath.Join(dir, roostdir.SanitizedDir, name)
	raw, err := os.ReadFile(filepath.Join(at, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var last map[string]any
	seq := 0.0
	for line := range strings.Lines(string(raw)) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		seq = max(seq, r["seq"].(float64))
		if r["phase"] == "crawl" && r["method"] == "GET" && r["status"] == 200.0 && r["body"] != nil {
			last = r
		}
	}
	u, err := url.Parse(last["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	u.Path, u.RawPath, u.RawQuery = target, "", ""
	file := filepath.Join(filepath.Dir(last["body"].(map[string]any)["file"].(string)), "grown.json")
	sum := sha256.Sum256([]byte(text))
	last["seq"], last["url"] = seq+1, u.String()
	last["body"] = map[string]any{"file": file, "len": len(text), "sha256": hex.EncodeToString(sum[:])}
	last["respHeaders"] = append([][2]string{{"Content-Type", "application/json"}, {"Content-Length", strconv.Itoa(len(text))}},
		headers...)
	line, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	for p, data := range map[string][]byte{file: []byte(text), "requests.jsonl": append(raw, append(line, '\n')...)} {
		if err := os.WriteFile(filepath.Join(at, p), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
