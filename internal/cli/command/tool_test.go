// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/exit"
)

var toolPaths = [][]string{{"capture"}, {"record"}, {"record", "verify"}, {"record", "ipmi"}, {"record", "sanitize"},
	{"capture", "sanitize"}, {"capture", "verify"}, {"serve"}, {"roost", "init"}, {"roost", "check"}}

func TestOneMalformedLine(t *testing.T) {
	for _, path := range toolPaths {
		name := "tyto " + strings.Join(path, " ")
		t.Run(name, func(t *testing.T) {
			want := name + ": a flag or an argument is unknown or malformed: see " + name + " --help\n"
			for _, bad := range []string{"--HUNTER2", "-HUNTER2", "--HUNTER2=HUNTER2"} {
				var stdout, stderr bytes.Buffer
				code := Main(append(path[:len(path):len(path)], bad), &stdout, &stderr)
				if code != 2 || stdout.Len() != 0 || stderr.String() != want {
					t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2, nothing, %q", bad, code, stdout.String(),
						stderr.String(), want)
				}
			}
		})
	}
	t.Run("a good flag set reaches the tool", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Main([]string{"capture", "--label", "p"}, &stdout, &stderr)
		if want := "tyto capture: --target is required\n"; code != 2 || stderr.String() != want {
			t.Errorf("exit %d, stderr %q; want 2 and the tool's own refusal %q", code, stderr.String(), want)
		}
	})
	t.Run("an argument to a command that takes none is the same refusal", func(t *testing.T) {
		var stderr bytes.Buffer
		code := Main([]string{"serve", "HUNTER2"}, &bytes.Buffer{}, &stderr)
		if want := "tyto serve: a flag or an argument is unknown or malformed: see tyto serve --help\n"; code != 2 ||
			stderr.String() != want {
			t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr.String(), want)
		}
	})
}

func TestFailureIsOnePlainLine(t *testing.T) {
	var stderr bytes.Buffer
	if code := Main([]string{"capture"}, &bytes.Buffer{}, &stderr); code != 2 ||
		stderr.String() != "tyto capture: --target is required\n" {
		t.Errorf("exit %d, stderr %q; want 2 and one plain line", code, stderr.String())
	}
}

func TestExitBlocks(t *testing.T) {
	for verb, path := range map[string][]string{"capture": {"capture"}, "record": {"record"},
		"record-verify": {"record", "verify"}, "record-summarize": {"record", "summarize"}, "record-ipmi": {"record", "ipmi"},
		"capture-sanitize": {"capture", "sanitize"}, "capture-verify": {"capture", "verify"},
		"record-sanitize": {"record", "sanitize"}, "serve": {"serve"},
		"roost": {"roost"}} {
		t.Run(verb, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join("testdata", "exits-"+verb+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := Main(append(path[:len(path):len(path)], "--help"), &stdout, &stderr); code != 0 {
				t.Fatalf("--help exited %d: %q", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), strings.TrimSuffix(string(golden), "\n")+"\n") {
				t.Errorf("the help of tyto %s lacks its exit block:\n%s\nin\n%s", verb, golden, stdout.String())
			}
		})
	}
	t.Run("the block is drawn from the rows", func(t *testing.T) {
		more := slices.Concat(capture.Exits, []exit.Row{{Kind: 13, Words: "a new row"}})
		golden, err := os.ReadFile(filepath.Join("testdata", "exits-capture.golden"))
		if err != nil {
			t.Fatal(err)
		}
		if exit.Block(more) == strings.TrimSuffix(string(golden), "\n") {
			t.Error("a row added to capture's table leaves its golden unchanged")
		}
		if exit.Block(capture.Exits) != strings.TrimSuffix(string(golden), "\n") {
			t.Errorf("capture's rows draw\n%s\nnot its golden\n%s", exit.Block(capture.Exits), golden)
		}
	})
}

func TestCaptureHelpIsPinned(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "help-capture.golden"))
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"capture", "--help"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("--help exited %d: %q", code, stderr.String())
	}
	if stdout.String() != string(golden) {
		t.Errorf("the help of tyto capture is\n%s\nwant\n%s", stdout.String(), golden)
	}
	t.Run("the golden is no help of another command", func(t *testing.T) {
		var other bytes.Buffer
		code := Main([]string{"capture", "sanitize", "--help"}, &other, &stderr)
		if code != 0 || other.String() == string(golden) {
			t.Errorf("tyto capture sanitize --help exited %d, or reads as tyto capture's", code)
		}
	})
}
