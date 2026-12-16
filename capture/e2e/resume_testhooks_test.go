// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/hooks"
)

// killRun runs r to the point the kill hook names as event and seq, and takes a copy of its directory
// there, which is what a kill leaves on disk; r.Out names the copy from then on, and killRun returns it.
// The run itself is held at that point until the test ends, so nothing it would do after, a deferred
// logout or a last journal write included, reaches the copy or the stub. Then it is let go with its
// context cancelled and its logout abandoned. The child-process kill holds the same points to a real
// SIGKILL.
func killRun(t *testing.T, r *capture.Run, event string, seq int) string {
	t.Helper()
	type copied struct {
		dir string
		err error
	}
	fired, held := make(chan copied, 1), make(chan struct{})
	from := r.Out.Path
	to := filepath.Join(t.TempDir(), "killed")
	var once sync.Once
	hooks.OnCaptureKill(func(e string, s int) {
		if e == event && s == seq {
			once.Do(func() {
				fired <- copied{to, copyTree(from, to)}
				<-held
			})
		}
	})
	defer hooks.OnCaptureKill(nil)
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	abandon := make(chan struct{})
	r.Abandon = abandon
	done := make(chan result, 1)
	go func() {
		sum, err := r.Do(ctx)
		done <- result{sum, err}
	}()
	select {
	case c := <-fired:
		t.Cleanup(func() {
			cancel()
			close(abandon)
			close(held)
			<-done
		})
		if c.err != nil {
			t.Fatal(c.err)
		}
		r.Out = atrest.Dir{Path: c.dir}
		return c.dir
	case res := <-done:
		cancel()
		t.Fatalf("the run ended before its kill at %s %d: %v", event, seq, res)
	}
	return ""
}

// watchRun runs r to its end in the bubble, calling f at each point the kill hook names.
func watchRun(t *testing.T, r *capture.Run, f func(event string, seq int)) result {
	t.Helper()
	hooks.OnCaptureKill(f)
	defer hooks.OnCaptureKill(nil)
	sum, err := r.Do(t.Context())
	return result{sum, err}
}

// killable is a run the tests kill and resume: newRun's, with settings a resume reads back.
func killable(t *testing.T, b *bmc) *capture.Run {
	t.Helper()
	r, _ := newRun(t, b)
	r.Limits.Pass2Changes = 10000
	return r
}

// resumeIn resumes the capture at dir against b, with edit's changes, and runs it to its end in the
// bubble. A resume refused before it runs reports the refusal's exit code.
func resumeIn(t *testing.T, b *bmc, dir string, edit func(*capture.Run)) result {
	t.Helper()
	r, err := capture.Resume(dir)
	if err != nil {
		return result{capture.Summary{Exit: exit.Code(err)}, err}
	}
	r.Auth.User, r.Auth.Password, r.Target = user, password, bmcURL(b)
	r.Clock, r.Dial, r.Resolver, r.Insecure = b.runClock, b.dial, noDNS(), true
	if edit != nil {
		edit(r)
	}
	sum, err := r.Do(t.Context())
	return result{sum, err}
}

// refusedResume holds when resuming dir exits 2 and sends nothing.
func refusedResume(t *testing.T, b *bmc, dir string, edit func(*capture.Run)) {
	t.Helper()
	n, before := len(b.Log()), treeOf(t, dir)
	if res := resumeIn(t, b, dir, edit); res.sum.Exit != 2 {
		t.Errorf("the resume = %v, want refused, exit 2", res)
	}
	if log := b.Log(); len(log) != n {
		t.Errorf("a refused resume sent %v", targets(log[n:]))
	}
	sameTree(t, dir, before)
}

// commandRefused holds when the command resuming dir against b, args added, exits 2, sends nothing and
// leaves dir as it was.
func commandRefused(t *testing.T, b *bmc, dir string, args ...string) {
	t.Helper()
	n, before := len(b.Log()), treeOf(t, dir)
	if got := command(t, append([]string{"--resume", dir, "--target", "https://" + b.Addr()}, args...)...); got.code != 2 {
		t.Errorf("resuming %s %v exited %d, want 2 (stderr %q)", dir, args, got.code, got.stderr)
	}
	if log := b.Log(); len(log) != n {
		t.Errorf("a refused resume sent %v", targets(log[n:]))
	}
	sameTree(t, dir, before)
}

// sameTree holds when every entry under dir is as before.
func sameTree(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after := treeOf(t, dir)
	for name, was := range before {
		if now, ok := after[name]; !ok || now != was {
			t.Errorf("a refused resume changed %s", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("a refused resume made %s", name)
		}
	}
}

// resumedSends holds when resuming dir is not refused: it ends with another code, its root GET sent.
func resumedSends(t *testing.T, b *bmc, dir string, edit func(*capture.Run)) result {
	t.Helper()
	n := len(b.Log())
	res := resumeIn(t, b, dir, edit)
	if res.sum.Exit == 2 || len(b.Log()) == n || b.Log()[n].Target != "/redfish/v1/" {
		t.Errorf("the resume = %v, sent %v; want it run, its root GET first", res, targets(b.Log()[n:]))
	}
	return res
}

// copyCapture copies the capture at dir as a kill left it to a directory of its own.
func copyCapture(t *testing.T, dir string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(dir, to); err != nil {
		t.Fatal(err)
	}
	return to
}

// copyTree copies the directory from to to, private as a capture is.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if e.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), data, 0o600)
	})
}

// replaceIn replaces old with new, once, in the file name of dir.
func replaceIn(t *testing.T, dir, name, old, new string) {
	t.Helper()
	p := filepath.Join(dir, name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%s holds no %q", name, old)
	}
	if err := os.WriteFile(p, bytes.Replace(data, []byte(old), []byte(new), 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

// editJournal rewrites the journal of dir through f, as JSON.
func editJournal(t *testing.T, dir string, f func(map[string]any)) {
	t.Helper()
	p := filepath.Join(dir, "journal")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var j map[string]any
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatal(err)
	}
	f(j)
	if data, err = json.Marshal(j); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func journalOf(t *testing.T, dir string) capdir.Journal {
	t.Helper()
	j, err := capdir.ReadJournal(dir)
	if err != nil {
		t.Fatalf("the journal of %s: %v", dir, err)
	}
	return j
}

// dryRun runs r's twin to its end against a stub of its own, made by serve, and returns its lines: where
// a kill falls in a run like it.
func dryRun(t *testing.T, serve func(t *testing.T) *bmc, edit func(*capture.Run)) []capdir.Request {
	t.Helper()
	b := serve(t)
	r := killable(t, b)
	if edit != nil {
		edit(r)
	}
	if res := driven(t, r, b); res.err != nil {
		t.Fatalf("the dry run = %v", res)
	}
	return readOut(t, r.Out).Requests
}

func outDir(t *testing.T, name string) atrest.Dir {
	t.Helper()
	out, err := atrest.Open("", filepath.Join(t.TempDir(), name), "plat", epoch)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func stopsAre(t *testing.T, runs []capdir.Run, want ...capdir.Stop) {
	t.Helper()
	var got []capdir.Stop
	for _, r := range runs {
		got = append(got, r.Stop)
	}
	if !slices.Equal(got, want) {
		t.Errorf("runs end %v, want %v", got, want)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// bmcURL is the target a run against b names, which a resume gives again.
func bmcURL(b *bmc) *url.URL { return &url.URL{Scheme: "https", Host: b.Addr()} }
