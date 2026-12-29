// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node"
)

const (
	firstReader  = "the-first-token-that-reads"
	secondReader = "the-second-token-that-reads"
)

// cleared is the status that the operator listener at base gives token for an act that a replay has.
func cleared(t *testing.T, base, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/admin/v1/protocol/faults/clear", strings.NewReader(`{"all":true}`))
	testkit.Must(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	testkit.Must(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func TestReadTokens(t *testing.T) {
	const told = "tyto serve: --admin-read-token-file "
	const kept = "; the last good one stays in use\n"
	t.Run("a file's tokens may only read, each ends with its line, and a bad file leaves the last good ones", func(t *testing.T) {
		files := func(admin string, readers ...string) map[string]string {
			return map[string]string{"token": admin, "readers": strings.Join(readers, "\n")}
		}
		m := volume(t, files(firstToken, "# one for each who looks", "", firstReader+" \r", secondReader, ""))
		lines, stderr := untokened(t, 2, false, replayedAt("--count", "2", "--admin-token-file", m.at("token"),
			"--admin-read-token-file", m.at("readers"))...)
		nodes := []string{"http://" + adminOf(t, lines[1]), "http://" + adminOf(t, lines[3])}
		// wants has the statuses of a read and of an act for each token.
		wants := func(when string, want map[string][2]int) {
			t.Helper()
			for _, at := range nodes {
				for token, codes := range want {
					if got := [2]int{answered(t, http.DefaultClient, at, token), cleared(t, at, token)}; got != codes {
						t.Errorf("%s: %q is answered %v, want %v", when, token, got, codes)
					}
				}
			}
		}
		all, reads, none := [2]int{200, 204}, [2]int{200, 403}, [2]int{401, 401}
		wants("at the start", map[string][2]int{firstToken: all, firstReader: reads, secondReader: reads, secondToken: none,
			"# one for each who looks": none})
		m.put(t, files(firstToken, secondReader))
		wants("without the first", map[string][2]int{firstToken: all, firstReader: none, secondReader: reads})
		started := stderr.String()
		m.put(t, files(firstToken, secondReader, firstToken))
		wants("with the admin's among them", map[string][2]int{firstToken: all, firstReader: none, secondReader: reads})
		m.put(t, files(secondToken, "MARKED-short"))
		wants("while one is short, as the admin's changes", map[string][2]int{firstToken: none, secondToken: all,
			firstReader: none, secondReader: reads})
		if got, want := strings.TrimPrefix(stderr.String(), started), told+"holds the admin's token on line 2: a token that may "+
			"only read is another"+kept; got != want {
			t.Errorf("stderr tells %q of a file that went bad and stayed so, want %q", got, want)
		}
		m.put(t, files(secondToken))
		wants("with an empty file", map[string][2]int{secondToken: all, firstReader: none, secondReader: none})
		m.put(t, files(secondReader, secondReader))
		wants("as a reader's becomes the admin's", map[string][2]int{secondToken: none, secondReader: all, firstReader: none})
		for _, token := range []string{firstToken, secondToken, firstReader, secondReader, "MARKED"} {
			if strings.Contains(stderr.String(), token) {
				t.Errorf("stderr holds %q", token)
			}
		}
	})
	t.Run("the environment gives one, beside an admin's that is drawn", func(t *testing.T) {
		lines, stderr := printing(t, func(k string) (string, bool) { return firstReader + "\n", k == "TYTO_ADMIN_READ_TOKEN" }, 3,
			replayedAt()...)
		at := "http://" + adminOf(t, lines[1])
		drawn, _ := strings.CutPrefix(lines[2], "token ")
		if read, act := answered(t, http.DefaultClient, at, firstReader), cleared(t, at, firstReader); read != 200 || act != 403 {
			t.Errorf("the reader is answered %d and %d, want 200 and 403", read, act)
		}
		if act := cleared(t, at, drawn); act != 204 {
			t.Errorf("the admin's drawn token is answered %d, want 204", act)
		}
		if strings.Contains(strings.Join(lines, "\n")+stderr.String(), firstReader) {
			t.Error("the reader's token is printed")
		}
	})
}

func TestReadTokenRefusals(t *testing.T) {
	const fifteen = "MARKED-fifteen-"
	const flag = "--admin-read-token-file"
	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprintf("MARKED-token-number-%02d", i)
	}
	m := volume(t, map[string]string{"good": firstReader, "short": "\n" + fifteen + "  \n", "admins": firstToken,
		"twice": firstReader + "\n#\n" + firstReader + "\n", "many": strings.Join(many, "\n")})
	for name, c := range map[string]struct {
		admin, env string
		args       []string
		want       string
	}{
		"a file that is not there": {firstToken, "", []string{flag, m.at("none")},
			flag + " names no regular file of at most 64 KiB that can be read"},
		"a short token": {firstToken, "", []string{flag, m.at("short")}, flag + " holds no token of at least 16 bytes on line 2"},
		"the admin's in the file": {firstToken, "", []string{flag, m.at("admins")},
			flag + " holds the admin's token on line 1: a token that may only read is another"},
		"one twice":  {firstToken, "", []string{flag, m.at("twice")}, flag + " holds the token of line 3 twice"},
		"65 of them": {firstToken, "", []string{flag, m.at("many")}, flag + " holds more than 64 tokens"},
		"two sources": {firstToken, firstReader, []string{flag, m.at("good")},
			flag + " and TYTO_ADMIN_READ_TOKEN each give the operator API's tokens that may only read: give one of the two"},
		"a short one in the environment": {firstToken, fifteen + "\n", nil,
			"TYTO_ADMIN_READ_TOKEN holds no token of at least 16 bytes on one line"},
		"two in the environment": {firstToken, firstReader + "\n" + secondReader, nil,
			"TYTO_ADMIN_READ_TOKEN holds no token of at least 16 bytes on one line"},
		"the admin's in the environment": {firstToken, firstToken, nil,
			"TYTO_ADMIN_READ_TOKEN holds the admin's token: a token that may only read is another"},
		"none of the admin's where one is needed": {"", firstReader, []string{"--admin-addr", "0.0.0.0:0"},
			"set TYTO_ADMIN_TOKEN to the operator API's token, of at least 16 bytes on one line, or name its file with " +
				"--admin-token-file"},
	} {
		t.Run(name, func(t *testing.T) {
			for variable, value := range map[string]string{"TYTO_ADMIN_TOKEN": c.admin, "TYTO_ADMIN_READ_TOKEN": c.env} {
				t.Setenv(variable, value)
				if value == "" {
					testkit.Must(t, os.Unsetenv(variable))
				}
			}
			code, stdout, stderr := ranServe(t, rootDump(t), append([]string{"--replay", "x"}, replayedAt(c.args...)...)...)
			if want := "tyto serve: " + c.want + "\n"; code != 2 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
			}
		})
	}
	t.Run("a file that is open to others", func(t *testing.T) {
		testkit.Must(t, os.Chmod(m.at("good"), 0o640))
		_, _, _, _, err := settings(Env{Stderr: io.Discard}, map[string]string{"replay": t.TempDir(),
			"accounts": accountsFile(t, replayAccount), "admin-read-token-file": m.at("good")})
		if err == nil || !strings.HasPrefix(err.Error(), flag+" names "+m.at("good")+", which is open to its group or others") {
			t.Errorf("it is taken, or refused with %v", err)
		}
	})
}

func FuzzReadTokens(f *testing.F) {
	for _, text := range []string{"", firstReader, firstReader + "\r\n" + secondReader,
		"#" + firstReader + "\n\n \t\n" + secondReader,
		firstReader + "\n" + firstReader, firstToken, "short", firstReader + "\x00", " " + firstReader,
		strings.Repeat(firstReader+"\n", 65)} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		tokens, err := readTokensIn(text, firstToken)
		if err != nil && tokens != nil || len(tokens) > maxReadTokens {
			t.Fatalf("%d tokens, %v", len(tokens), err)
		}
		lines := strings.Split(text, "\n")
		for i, token := range tokens {
			from := func(line string) bool { return bearable(line) == token }
			if len(token) < node.MinToken || token == firstToken || token[0] == '#' || slices.Contains(tokens[:i], token) ||
				!slices.ContainsFunc(lines, from) {
				t.Fatalf("token %d of %d is short, the admin's, a remark, there twice or on no line", i, len(tokens))
			}
		}
	})
}
