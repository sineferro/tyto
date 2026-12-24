// SPDX-License-Identifier: BSD-3-Clause

package roosttools_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpFalse(t *testing.T) {
	t.Run("--help=false is no setting: each command goes on to its own checks", func(t *testing.T) {
		for _, c := range []struct {
			args    []string
			environ []string
			want    string
		}{
			{[]string{"capture", "--help=false"}, nil, "--target is required"},
			{[]string{"record", "--help=false"}, nil, "--intent is required: read-only or write"},
			{[]string{"capture", "sanitize", "--help=false"}, nil, "--in is required"},
			{[]string{"capture", "verify", "--help=false"}, nil, "--in is required"},
			{[]string{"record", "sanitize", "--help=false"}, nil, "--trace or --metrics is required"},
		} {
			var stdout, stderr bytes.Buffer
			if code := Run(context.Background(), c.args, c.environ, nil, &stdout, &stderr); code != 2 ||
				!strings.Contains(stderr.String(), c.want) || strings.Contains(stderr.String(), "help") {
				t.Errorf("%q: exit %d, stderr %q; want 2 and the command's own %q", c.args, code, stderr.String(), c.want)
			}
		}
	})
	t.Run("record ipmi --help=false runs ipmitool", func(t *testing.T) {
		dir := t.TempDir()
		tool, log := filepath.Join(dir, "ipmitool"), filepath.Join(dir, "log")
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"record", "ipmi", "--help=false", "--log", log, "--ipmitool", tool, "chassis"}, &stdout,
			&stderr); code != 7 {
			t.Errorf("exit %d, stderr %q; want ipmitool's 7", code, stderr.String())
		}
	})
}
