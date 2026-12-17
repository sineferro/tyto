// SPDX-License-Identifier: BSD-3-Clause

package ipmi

// The algorithms, by the numbers a session is proposed with. A value may hold a number this package does not speak.
type (
	Authentication  uint8
	Integrity       uint8
	Confidentiality uint8
)

// The algorithms served.
const (
	AuthenticationNone       Authentication = 0x00
	AuthenticationHMACSHA1   Authentication = 0x01
	AuthenticationHMACMD5    Authentication = 0x02
	AuthenticationHMACSHA256 Authentication = 0x03

	IntegrityNone       Integrity = 0x00
	IntegrityHMACSHA1   Integrity = 0x01
	IntegrityHMACMD5    Integrity = 0x02
	IntegrityHMACSHA256 Integrity = 0x04

	ConfidentialityNone      Confidentiality = 0x00
	ConfidentialityAESCBC128 Confidentiality = 0x01
)

// Suite is a cipher suite: its id and its algorithms. The zero Suite is suite 0, which authenticates nobody and protects
// nothing, so a Suite that was never set is a login for anyone: suite 0 is to be chosen, never fallen into.
type Suite struct {
	ID              uint8
	Authentication  Authentication
	Integrity       Integrity
	Confidentiality Confidentiality
}

// suiteTable is the suites of the specification's table whose algorithms are all served.
var suiteTable = [...]Suite{
	{0, AuthenticationNone, IntegrityNone, ConfidentialityNone},
	{1, AuthenticationHMACSHA1, IntegrityNone, ConfidentialityNone},
	{2, AuthenticationHMACSHA1, IntegrityHMACSHA1, ConfidentialityNone},
	{3, AuthenticationHMACSHA1, IntegrityHMACSHA1, ConfidentialityAESCBC128},
	{6, AuthenticationHMACMD5, IntegrityNone, ConfidentialityNone},
	{7, AuthenticationHMACMD5, IntegrityHMACMD5, ConfidentialityNone},
	{8, AuthenticationHMACMD5, IntegrityHMACMD5, ConfidentialityAESCBC128},
	{15, AuthenticationHMACSHA256, IntegrityNone, ConfidentialityNone},
	{16, AuthenticationHMACSHA256, IntegrityHMACSHA256, ConfidentialityNone},
	{17, AuthenticationHMACSHA256, IntegrityHMACSHA256, ConfidentialityAESCBC128},
}

// MostSuites is the most cipher suites that a LAN configuration tells the levels of.
const MostSuites = 16

const _ = uint(MostSuites - len(suiteTable)) // which a table of more would not build with

// LookupSuite is the cipher suite of an id. Only a suite whose every algorithm is served is found.
func LookupSuite(id uint8) (Suite, bool) {
	for _, s := range suiteTable {
		if s.ID == id {
			return s, true
		}
	}
	return Suite{}, false
}

// AppendRecord appends the suite's record, as Get Channel Cipher Suites lists it. The record names each of the three
// algorithms, none included.
func (s Suite) AppendRecord(b []byte) []byte {
	return append(b, 0xc0, s.ID, byte(s.Authentication), 0x40|byte(s.Integrity), 0x80|byte(s.Confidentiality))
}

// SuiteOf is the cipher suite that has the three algorithms, which a managed system is given in place of an id.
func SuiteOf(a Authentication, i Integrity, c Confidentiality) (Suite, bool) {
	for _, s := range suiteTable {
		if s.Authentication == a && s.Integrity == i && s.Confidentiality == c {
			return s, true
		}
	}
	return Suite{}, false
}
