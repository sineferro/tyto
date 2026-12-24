// SPDX-License-Identifier: BSD-3-Clause

package journal_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/internal/format/capdir"
)

// journalSettings are the settings a journal records, by flag name.
var journalSettings = []string{"target", "platform", "role", "note", "auth", "family", "no-probes", "pass2", "interval",
	"timeout", "max-body", "backoff-base", "backoff-cap", "retries", "error-run", "max-requests", "max-runtime",
	"relogin-window", "latency-factor", "health-fails", "max-unhealthy", "probe-timeout", "log-pages", "log-entries",
	"max-members", "max-links", "max-link-bytes", "pass2-delay", "pass2-changes", "state", "unit"}

var start = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newDir(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sampleJournal() journal.Journal {
	settings := map[string]string{}
	for _, name := range journalSettings {
		settings[name] = name + "-value"
	}
	return journal.Journal{Seq: 12, Written: start.Add(time.Minute), Settings: settings, Requests: 12, RuntimeMS: 60000,
		UnhealthyMS: 5000, Backoff: 1, ErrorRun: 2, Guards: capdir.Guards{Backoff: 1},
		Sessions:       []string{"/redfish/v1/SessionService/Sessions/2", "/redfish/v1/SessionService/Sessions/1"},
		ScrubSalt:      strings.Repeat("cd", 32),
		Secrets:        [][]journal.Digest{{{Len: 16, MAC: strings.Repeat("0f", 16)}}},
		HiddenSessions: []journal.Digest{{Len: 52, MAC: strings.Repeat("e1", 16)}},
		LeafSHA256:     strings.Repeat("ab", 32),
		TLS: &capdir.TLSFacts{Version: "TLS 1.3", Cipher: "TLS_AES_128_GCM_SHA256",
			LeafSHA256: strings.Repeat("ab", 32)},
		Skew: &capdir.Skew{MS: -9000, Seq: 1}, Probes: []journal.SentProbe{{ID: "only", Seq: 11}, {ID: "unknown-path"}},
		Pass2: false, Stop: "", Runs: []capdir.Run{{Start: start, Stop: "killed"},
			{Start: start.Add(time.Hour), GapMS: 3000, StaleLogout: []string{"ok", "failed"}},
		}}
}

// journalText is the sample journal as the writer writes it.
func journalText(t testing.TB) []byte {
	t.Helper()
	dir := newDir(t)
	if err := journal.Write(dir, sampleJournal()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "journal"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A journal the reader would refuse is refused, and the one before it stays byte for byte.
func TestJournalWriterRefuses(t *testing.T) {
	for name, spoil := range map[string]func(*journal.Journal){
		"a sequence number below zero":   func(j *journal.Journal) { j.Seq = -1 },
		"a leaf fingerprint in capitals": func(j *journal.Journal) { j.LeafSHA256 = "AB" },
		"a session that is empty":        func(j *journal.Journal) { j.Sessions = []string{""} },
		"a note over its bound":          func(j *journal.Journal) { j.Settings["note"] = strings.Repeat("x", 64<<10) },
		"a setting that holds a secret":  func(j *journal.Journal) { j.Settings["password"] = "fake-pass" },
		"a run's gap below zero":         func(j *journal.Journal) { j.Runs[1].GapMS = -5 },
		"digests with no salt":           func(j *journal.Journal) { j.ScrubSalt = "" },
		"a salt in capitals":             func(j *journal.Journal) { j.ScrubSalt = strings.Repeat("CD", 32) },
		"a salt of 31 bytes":             func(j *journal.Journal) { j.ScrubSalt = strings.Repeat("cd", 31) },
		"a hidden session past the bound": func(j *journal.Journal) {
			j.HiddenSessions = slices.Repeat(j.HiddenSessions, journal.MaxSessions-len(j.Sessions)+1)
		},
		"a token past the bound": func(j *journal.Journal) {
			j.Secrets = slices.Repeat(j.Secrets, journal.MaxSecrets+1)
		},
		"a token of 65 forms": func(j *journal.Journal) { j.Secrets[0] = slices.Repeat(j.Secrets[0], 65) },
		"digests of one length past the bound": func(j *journal.Journal) {
			j.Secrets = [][]journal.Digest{}
			for i := range journal.MaxLengths + 1 { // within the bounds on tokens and on forms
				if i%9 == 0 {
					j.Secrets = append(j.Secrets, nil)
				}
				j.Secrets[i/9] = append(j.Secrets[i/9], journal.Digest{Len: i + 1, MAC: strings.Repeat("0f", 16)})
			}
		},
		"a digest of no bytes":       func(j *journal.Journal) { j.Secrets[0][0].Len = 0 },
		"a digest past its bound":    func(j *journal.Journal) { j.HiddenSessions[0].Len = 32<<10 + 1 },
		"a MAC of 15 bytes":          func(j *journal.Journal) { j.Secrets[0][0].MAC = strings.Repeat("0f", 15) },
		"a MAC in capitals":          func(j *journal.Journal) { j.HiddenSessions[0].MAC = strings.Repeat("0F", 16) },
		"secrets dropped below zero": func(j *journal.Journal) { j.SecretsDropped = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			dir := newDir(t)
			if err := journal.Write(dir, sampleJournal()); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(dir, "journal"))
			if err != nil {
				t.Fatal(err)
			}
			j := sampleJournal()
			spoil(&j)
			if err := journal.Write(dir, j); err == nil {
				t.Fatal("Write = nil, want a refusal")
			}
			if now, err := os.ReadFile(filepath.Join(dir, "journal")); err != nil || !bytes.Equal(now, before) {
				t.Errorf("a refused journal changed the one before it (%v)", err)
			}
		})
	}
}

func TestJournalWithoutLeaf(t *testing.T) {
	dir := newDir(t)
	j := sampleJournal()
	j.LeafSHA256 = ""
	if err := journal.Write(dir, j); err != nil {
		t.Errorf("a journal with no leaf fingerprint refused: %v", err)
	}
}

// FuzzJournal holds the journal's reader and writer to one another: what the reader takes, the writer
// writes, it reads back equal, and written twice it is the same bytes; nothing over MaxBytes bytes is
// read.
func FuzzJournal(f *testing.F) {
	text := string(journalText(f))
	f.Add([]byte(text))
	for _, spoil := range [][2]string{
		{`{"seq":12,`, `{"seq":12,"colour":"red",`},
		{`{"seq":12,`, `{`},
		{`"seq":12,`, `"seq":-1,`},
		{`"note":"note-value"`, `"note":"` + strings.Repeat("x", 64<<10) + `"`},
		{`"sessions":[`, `"sessions":["/redfish/v1/SessionService/Sessions/3",`},
		{`"settings":{`, `"settings":{"password":"fake-pass",`},
		{`"max-members":"max-members-value",`, ``},
		{`"leafSha256":"abab`, `"leafSha256":"ABAB`},
		{`"gap_ms":3000`, `"gap_ms":-1`},
		{`"staleLogout":["ok","failed"]`, `"staleLogout":["gone"]`},
		{`"stop":"killed"`, `"stop":""`},
		{`"written":"2026-12-01T10:01:00Z"`, `"written":"2026-12-01T10:01:00+00:00"`},
		{`"probes":[`, `"probes":null,"x":[`},
		{`"skew":{"ms":-9000,"seq":1}`, `"skew":{"ms":-9000,"seq":0}`},
	} {
		f.Add([]byte(strings.Replace(text, spoil[0], spoil[1], 1)))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		in := newDir(t)
		if err := os.WriteFile(filepath.Join(in, "journal"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := journal.Read(in)
		if err == nil && len(data) > journal.MaxBytes {
			t.Fatalf("the reader took %d bytes, over %d", len(data), journal.MaxBytes)
		}
		if err != nil {
			return
		}
		out := newDir(t)
		if err := journal.Write(out, j); err != nil {
			t.Fatalf("the writer refuses what the reader took: %v", err)
		}
		first, err := os.ReadFile(filepath.Join(out, "journal"))
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Write(out, j); err != nil {
			t.Fatal(err)
		}
		if again, err := os.ReadFile(filepath.Join(out, "journal")); err != nil || !bytes.Equal(again, first) {
			t.Fatalf("written twice: %q then %q (%v)", first, again, err)
		}
		back, err := journal.Read(out)
		if err != nil {
			t.Fatalf("what the writer wrote does not read back: %v", err)
		}
		if !reflect.DeepEqual(back, j) {
			t.Fatalf("read back %+v, want %+v", back, j)
		}
	})
}
