// SPDX-License-Identifier: BSD-3-Clause

// Package journal reads and writes the journal of a capture directory: the state that a capture which can still be
// resumed keeps beside its lines.
package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/strictjson"
)

// MaxBytes is the most bytes a journal holds.
const MaxBytes = 64 << 10

// MaxSessions is the most undeleted session paths a journal holds, named and hidden.
const MaxSessions = 4

// MaxSecrets is the most tokens a journal holds the digests of; maxForms the most digests it holds of one, and
// MaxLengths the most lengths among all of them, which a resume's scrub pays for each byte.
const (
	MaxSecrets = 8
	maxForms   = 64
	MaxLengths = 64
	MaxDigest  = 32 << 10 // the longest value digested: a token's every form is shorter
)

// Journal is the state a capture that can still be resumed keeps beside its lines: what no line can
// rebuild. It never holds a credential.
type Journal struct {
	Seq         int               `json:"seq"` // the last line written
	Written     time.Time         `json:"written"`
	Settings    map[string]string `json:"settings"` // the first run's, by journal key, as text
	Requests    int               `json:"requests"` // counted toward the request cap
	RuntimeMS   int64             `json:"runtime_ms"`
	UnhealthyMS int64             `json:"unhealthy_ms"`
	Backoff     int               `json:"backoffCount"` // failures in a row, which double the next wait
	ErrorRun    int               `json:"errorRun"`
	Guards      capdir.Guards     `json:"guards"`
	Sessions    []string          `json:"sessions"` // not yet deleted, the current one first
	// SessionsDropped counts the sessions dropped from Sessions to bound it whose DELETE has not yet come
	// back ok or gone.
	SessionsDropped int `json:"sessionsDropped"`
	// ScrubSalt is the capture's salt, in hex, that a resume draws the key to the earlier runs' secrets from.
	ScrubSalt string `json:"scrubSalt,omitzero"`
	// Secrets are, for each token the runs issued, oldest first, the digests of its forms. SecretsDropped counts
	// the tokens dropped from it to bound it.
	Secrets        [][]Digest `json:"secrets,omitzero"`
	SecretsDropped int        `json:"secretsDropped,omitzero"`
	// HiddenSessions are the digests of the undeleted sessions whose paths hold a secret, which Sessions cannot name.
	HiddenSessions []Digest         `json:"hiddenSessions,omitzero"`
	LeafSHA256     string           `json:"leafSha256"`
	TLS            *capdir.TLSFacts `json:"tls,omitzero"`
	Skew           *capdir.Skew     `json:"skew,omitzero"`
	Probes         []SentProbe      `json:"probes"`
	Pass2          bool             `json:"pass2"` // a pass2 line was written
	Stop           capdir.Stop      `json:"stop"`  // empty while a run is running
	Runs           []capdir.Run     `json:"runs"`
}

// Digest is a value as a key knows it: its length and a MAC in hex, so a run can know the value again, met whole,
// without holding it. It holds nothing else: a value derived from the key alone would let a guess at the password
// be tested.
type Digest struct {
	Len int    `json:"len"`
	MAC string `json:"mac"`
}

// SentProbe is a probe about to be sent, or sent: its line once written, 0 until then.
type SentProbe struct {
	ID  capdir.ProbeID `json:"id"`
	Seq int            `json:"seq"`
}

// journalKeys are the settings a journal records, by journal key: the flag name of the build that wrote it.
var journalKeys = []string{"target", "platform", "role", "note", "auth", "family", "no-probes", "pass2", "interval",
	"timeout", "max-body", "backoff-base", "backoff-cap", "retries", "error-run", "max-requests", "max-runtime",
	"relogin-window", "latency-factor", "health-fails", "max-unhealthy", "probe-timeout", "log-pages", "log-entries",
	"max-members", "max-links", "max-link-bytes", "pass2-delay", "pass2-changes", "state", "unit"}

// Read reads the journal of the capture directory at dir, refusing one over MaxBytes bytes, one
// that is a symlink or not a regular file, and anything the format does not allow.
func Read(dir string) (Journal, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Journal{}, err
	}
	defer root.Close()
	data, err := atrest.ReadRegular(root, "journal", MaxBytes)
	if err != nil {
		return Journal{}, err
	}
	var j Journal
	if err := strictjson.Decode(data, &j); err != nil {
		return Journal{}, fmt.Errorf("capdir: journal: %w", err)
	}
	if err := checkJournal(j); err != nil {
		return Journal{}, fmt.Errorf("capdir: journal: %w", err)
	}
	return j, nil
}

// Write replaces the journal of the capture directory at dir with j, renaming a new file over it, so it is never seen
// part-written. It refuses, writing nothing, what Read would refuse.
func Write(dir string, j Journal) error {
	line, err := strictjson.CheckedLine("journal", j, checkJournal)
	if err != nil {
		return err
	}
	if len(line) > MaxBytes {
		return fmt.Errorf("capdir: journal over %d bytes", MaxBytes)
	}
	return in(dir, func(root *os.Root) error { return strictjson.Replace(root, "journal", line) })
}

// Remove removes the journal of the capture directory at dir, once the capture can no longer be resumed.
func Remove(dir string) error {
	return in(dir, func(root *os.Root) error {
		if err := root.Remove("journal"); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

// in runs f on the directory at dir opened as a root, so nothing f opens is reached through a symlink out of it.
func in(dir string, f func(*os.Root) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	return errors.Join(f(root), root.Close())
}

func checkJournal(j Journal) error {
	switch {
	case j.Written.Location() != time.UTC:
		return errors.New("written is not in UTC with a Z")
	case j.Seq < 0 || j.Requests < 0 || j.RuntimeMS < 0 || j.UnhealthyMS < 0 || j.Backoff < 0 || j.ErrorRun < 0 ||
		j.SessionsDropped < 0:
		return errors.New("a count below zero")
	case min(j.Guards.Backoff, j.Guards.Errors, j.Guards.Latency) < 0:
		return errors.New("a guard below zero")
	case len(j.Sessions)+len(j.HiddenSessions) > MaxSessions || slices.Contains(j.Sessions, ""):
		return fmt.Errorf("%d sessions", len(j.Sessions)+len(j.HiddenSessions))
	case j.SecretsDropped < 0 || len(j.Secrets) > MaxSecrets:
		return fmt.Errorf("%d secrets", len(j.Secrets))
	case !fingerprint(j.ScrubSalt) || j.ScrubSalt == "" && (len(j.Secrets) > 0 || len(j.HiddenSessions) > 0):
		return errors.New("scrubSalt is not 32 bytes in lower-case hex")
	case !fingerprint(j.LeafSHA256):
		return errors.New("leafSha256 is not a SHA-256 in lower-case hex")
	case j.Skew != nil && j.Skew.Seq < 1:
		return fmt.Errorf("skew at seq %d", j.Skew.Seq)
	case j.Stop != "" && !slices.Contains(capdir.Stops(), j.Stop):
		return errors.New("a stop no run gives")
	case len(j.Runs) == 0:
		return errors.New("no runs")
	}
	if len(j.Settings) != len(journalKeys) {
		return fmt.Errorf("%d settings, want %d", len(j.Settings), len(journalKeys))
	}
	for _, name := range journalKeys {
		if _, ok := j.Settings[name]; !ok {
			return fmt.Errorf("no setting %s", name)
		}
	}
	lengths := map[int]bool{}
	for _, forms := range append(slices.Clone(j.Secrets), j.HiddenSessions) {
		if len(forms) > maxForms {
			return fmt.Errorf("%d digests of one secret", len(forms))
		}
		for _, d := range forms {
			if d.Len < 1 || d.Len > MaxDigest || len(d.MAC) != 32 || !lowerHex(d.MAC) {
				return errors.New("a digest the scrub gives no secret")
			}
			lengths[d.Len] = true
		}
	}
	if len(lengths) > MaxLengths {
		return fmt.Errorf("digests of %d lengths", len(lengths))
	}
	for i, p := range j.Probes {
		if p.ID == "" || p.Seq < 0 {
			return fmt.Errorf("probe %d", i)
		}
	}
	return capdir.CheckRuns(j.Runs, true)
}

func lowerHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// fingerprint is empty, or a SHA-256 in lower-case hex.
func fingerprint(s string) bool { return s == "" || len(s) == 2*sha256.Size && lowerHex(s) }
