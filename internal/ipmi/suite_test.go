// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"testing"
)

// The suites of the specification's table whose algorithms are all served, and their records.
var suites = map[uint8]struct {
	suite  Suite
	record string
}{
	0:  {Suite{0, AuthenticationNone, IntegrityNone, ConfidentialityNone}, "c000 00 40 80"},
	1:  {Suite{1, AuthenticationHMACSHA1, IntegrityNone, ConfidentialityNone}, "c001 01 40 80"},
	2:  {Suite{2, AuthenticationHMACSHA1, IntegrityHMACSHA1, ConfidentialityNone}, "c002 01 41 80"},
	3:  {Suite{3, AuthenticationHMACSHA1, IntegrityHMACSHA1, ConfidentialityAESCBC128}, "c003 01 41 81"},
	6:  {Suite{6, AuthenticationHMACMD5, IntegrityNone, ConfidentialityNone}, "c006 02 40 80"},
	7:  {Suite{7, AuthenticationHMACMD5, IntegrityHMACMD5, ConfidentialityNone}, "c007 02 42 80"},
	8:  {Suite{8, AuthenticationHMACMD5, IntegrityHMACMD5, ConfidentialityAESCBC128}, "c008 02 42 81"},
	15: {Suite{15, AuthenticationHMACSHA256, IntegrityNone, ConfidentialityNone}, "c00f 03 40 80"},
	16: {Suite{16, AuthenticationHMACSHA256, IntegrityHMACSHA256, ConfidentialityNone}, "c010 03 44 80"},
	17: {Suite{17, AuthenticationHMACSHA256, IntegrityHMACSHA256, ConfidentialityAESCBC128}, "c011 03 44 81"},
}

func TestSuites(t *testing.T) {
	for i := range 0x100 {
		id := uint8(i)
		want, served := suites[id]
		if got, ok := LookupSuite(id); ok != served || got != want.suite {
			t.Errorf("suite %d is %+v, %v, want %+v, %v", id, got, ok, want.suite, served)
		}
		if !served {
			continue
		}
		before := []byte{0xaa}
		if got, record := want.suite.AppendRecord(before), fromHex("aa"+want.record); !bytes.Equal(got, record) {
			t.Errorf("suite %d is listed as %x, want %x", id, got, record)
		}
	}
}

// A server is given three algorithms and answers with the suite that has them.
func TestSuiteOfAlgorithms(t *testing.T) {
	for id, want := range suites {
		s := want.suite
		if got, ok := SuiteOf(s.Authentication, s.Integrity, s.Confidentiality); !ok || got != s {
			t.Errorf("suite %d is found as %+v, %v", id, got, ok)
		}
	}
	for _, c := range []struct {
		name string
		a    Authentication
		i    Integrity
		c    Confidentiality
	}{
		{"an integrity algorithm of another hash", AuthenticationHMACSHA1, IntegrityHMACSHA256, ConfidentialityNone},
		{"encryption without integrity", AuthenticationHMACSHA1, IntegrityNone, ConfidentialityAESCBC128},
		{"an algorithm that is not served", 0x3f, IntegrityNone, ConfidentialityNone},
	} {
		if got, ok := SuiteOf(c.a, c.i, c.c); ok || got != (Suite{}) {
			t.Errorf("%s is found as %+v", c.name, got)
		}
	}
}
