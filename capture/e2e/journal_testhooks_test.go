// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture/journal"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// journalRenames are set where the system can watch a directory's files change.
var journalRenames []trip

// readsAs is whether text reads as a journal.
func readsAs(t *testing.T, text string) error {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "journal"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := journal.Read(dir)
	return err
}

func TestJournal(t *testing.T) {
	t.Run("T-CAP-246", func(t *testing.T) {
		t.Run("(a) the reader refuses what the table rules out, and reads the rest", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			dir := killRun(t, r, "journal", 2)
			dir = killRun(t, resumeRun(t, b, dir), "journal", 4) // two runs, two sessions
			written, err := os.ReadFile(filepath.Join(dir, "journal"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(written)
			if err := readsAs(t, text); err != nil {
				t.Fatalf("the journal as the run wrote it does not read back: %v", err)
			}
			paths := func(n int) string {
				var p []string
				for i := 1; i <= n; i++ {
					p = append(p, `"`+coll+"/"+itoa(i)+`"`)
				}
				return `"sessions":[` + strings.Join(p, ",") + `]`
			}
			sessions := regexp.MustCompile(`"sessions":\[[^]]*\]`).FindString(text)
			leaf := regexp.MustCompile(`"leafSha256":"[0-9a-f]{64}"`).FindString(text)
			runs := regexp.MustCompile(`"runs":\[.*\]`).FindString(text)
			written2 := regexp.MustCompile(`"written":"[^"]*",`).FindString(text)
			guards := regexp.MustCompile(`"guards":\{[^}]*\},`).FindString(text)
			for name, spoil := range map[string][2]string{
				"an unknown field":            {`{"seq":4,`, `{"colour":"red","seq":4,`},
				"a key twice":                 {`{"seq":4,`, `{"seq":4,"seq":4,`},
				"a key in another case":       {`{"seq":4,`, `{"Seq":4,`},
				"no seq":                      {`{"seq":4,`, `{`},
				"no written":                  {written2, ``},
				"no guards":                   {guards, ``},
				"over 64 KiB":                 {`"note":""`, `"note":"` + strings.Repeat("x", 64<<10) + `"`},
				"five sessions":               {sessions, paths(5)},
				"four sessions, kept":         {sessions, paths(4)},
				"an empty session":            {sessions, `"sessions":[""]`},
				"sessionsDropped -1":          {`"sessionsDropped":0`, `"sessionsDropped":-1`},
				"sessionsDropped 2, kept":     {`"sessionsDropped":0`, `"sessionsDropped":2`},
				"a leaf in upper case":        {leaf, strings.ToUpper(leaf[:14]) + strings.ToUpper(leaf[14:])},
				"a short leaf":                {leaf, `"leafSha256":"abcd"`},
				"a leaf not hex":              {leaf, `"leafSha256":"` + strings.Repeat("zz", 32) + `"`},
				"a credential":                {`"settings":{`, `"settings":{"password":"` + password + `",`},
				"a setting renamed":           {`"note":`, `"notes":`},
				"a setting missing":           {`"note":"",`, ``},
				"no runs":                     {runs, `"runs":[]`},
				"staleLogout on the first":    {`"stop":"killed"}`, `"stop":"killed","staleLogout":[]}`},
				"no staleLogout on a resume":  {`,"staleLogout":[]`, ``},
				"a staleLogout unknown":       {`"staleLogout":[]`, `"staleLogout":["bye"]`},
				"a staleLogout gone, kept":    {`"staleLogout":[]`, `"staleLogout":["gone"]`},
				"a stop unknown":              {`"pass2":false,"stop":""`, `"pass2":false,"stop":"later"`},
				"a stop of a run, kept":       {`"pass2":false,"stop":""`, `"pass2":false,"stop":"max-runtime"`},
				"a run's stop unknown":        {`"stop":"killed"}`, `"stop":"slain"}`},
				"a run's stop of a run, kept": {`"stop":"killed"}`, `"stop":"signal"}`},
			} {
				if spoil[0] == "" || !strings.Contains(text, spoil[0]) {
					t.Fatalf("%s: the journal holds no %q", name, spoil[0])
				}
				err := readsAs(t, strings.Replace(text, spoil[0], spoil[1], 1))
				if kept := strings.HasSuffix(name, "kept"); kept != (err == nil) {
					t.Errorf("%s: read with %v", name, err)
				}
			}
			// 64 KiB is read, a byte more is not; the writer refuses more and leaves the journal before it.
			pad := journal.MaxBytes - len(text)
			for _, c := range []struct {
				extra int
				read  bool
			}{{0, true}, {1, false}} {
				big := strings.Replace(text, `"note":""`, `"note":"`+strings.Repeat("x", pad+c.extra)+`"`, 1)
				if err := readsAs(t, big); (err == nil) != c.read || len(big) != journal.MaxBytes+c.extra {
					t.Errorf("a journal of %d bytes: read with %v, want read %v", len(big), err, c.read)
				}
			}
			j := journalOf(t, dir)
			out := outDir(t, "writer")
			_, err = capdir.Create(out.Path, marker.Capture, capdir.Capture{Start: epoch, End: epoch, Logout: "none",
				Pass2: "none"})
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.Write(out.Path, j); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(out.Path, "journal"))
			j.Settings["note"] = strings.Repeat("x", journal.MaxBytes)
			if err := journal.Write(out.Path, j); err == nil {
				t.Error("the writer took a journal over 64 KiB")
			}
			if now, err := os.ReadFile(filepath.Join(out.Path, "journal")); err != nil || string(now) != string(before) {
				t.Errorf("a refused journal changed the one before it (%v)", err)
			}
		}))

		t.Run("(b) one journal write after each line, its seq the line's, its stop empty while the run runs",
			inBubble(func(t *testing.T) {
				b := serve(t, nil)
				r := killable(t, b)
				r.Limits.MaxRequests = 7
				ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
				dir := r.Out.Path
				resumed := resumeRun(t, b, dir)
				resumed.Limits.MaxRequests = 1000
				var events []string
				last := len(readOut(t, resumed.Out).Requests)
				res := watchRun(t, resumed, func(event string, seq int) {
					if event != "line" && event != "journal" {
						return
					}
					events = append(events, event+" "+itoa(seq))
					if event == "journal" {
						if j, err := journal.Read(dir); err != nil || j.Seq != seq || j.Stop != "" {
							t.Errorf("at journal %d the journal reads %d, stop %q (%v); want %d, no stop", seq, j.Seq, j.Stop,
								err, seq)
						}
					}
				})
				clean(t, res)
				want := []string{"journal " + itoa(last)} // after its repairs, before its first line
				for seq := last + 1; seq <= len(readOut(t, resumed.Out).Requests); seq++ {
					want = append(want, "line "+itoa(seq), "journal "+itoa(seq))
				}
				if strings.Join(events, ",") != strings.Join(want, ",") {
					t.Errorf("the resume wrote %v, want %v", events, want)
				}
			}))

		t.Run("(c) files a kill left in the middle of a write are removed; the journal read is the old one",
			inBubble(func(t *testing.T) {
				b := serve(t, nil)
				r := killable(t, b)
				dir := killRun(t, r, "line", 6)
				old, err := os.ReadFile(filepath.Join(dir, "journal"))
				if err != nil {
					t.Fatal(err)
				}
				// What a kill in the middle of the next write leaves beside it: part of the new one.
				stray := filepath.Join(dir, ".journal.tmp")
				if err := os.WriteFile(stray, old[:len(old)/2], 0o600); err != nil {
					t.Fatal(err)
				}
				if j := journalOf(t, dir); j.Seq != 5 {
					t.Fatalf("the journal read %d, want the old one, 5", j.Seq)
				}
				clean(t, resumeIn(t, b, dir, nil))
				if _, err := os.Lstat(stray); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the half-written journal is still there (%v)", err)
				}
			}))

		t.Run("(d) none after a complete run, one after a stop; removing none is no error", inBubble(func(t *testing.T) {
			b := serve(t, nil)
			r := killable(t, b)
			clean(t, driven(t, r, b))
			if _, err := os.Lstat(filepath.Join(r.Out.Path, "journal")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a complete capture holds a journal (%v)", err)
			}
			r = killable(t, b)
			r.Limits.MaxRequests = 7
			ended(t, driven(t, r, b), r.Out.Path, 10, "max-requests")
			if j := journalOf(t, r.Out.Path); j.Stop != "max-requests" || j.Seq != 8 {
				t.Errorf("the stopped capture's journal ends %q at %d, want max-requests at 8, its logout", j.Stop, j.Seq)
			}
			out := outDir(t, "none")
			_, err := capdir.Create(out.Path, marker.Capture, capdir.Capture{Start: epoch, End: epoch, Logout: "none",
				Pass2: "none"})
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.Remove(out.Path); err != nil {
				t.Errorf("removing a journal that is not there: %v", err)
			}
		}))

		for _, trip := range journalRenames {
			t.Run(trip.name, trip.run)
		}
		if len(journalRenames) == 0 {
			t.Run("the journal is renamed into place", func(t *testing.T) {
				t.Skip("only a system that can watch a directory can see how the journal is written")
			})
		}
	})
}
