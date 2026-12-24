// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/platform/profile"
)

const (
	maxCredential = 1 << 10 // the most bytes of a user name or password, and of a token
	maxLogin      = 4 << 10 // the most bytes of a session create's body
	maxLog        = 4096    // the most entries the request log keeps
	maxLogField   = 1 << 10 // the most bytes of a method, a path or a query one entry keeps
	maxLogBytes   = 1 << 22 // the most method, path and query bytes the request log keeps
	maxService    = 1 << 16 // the most bytes of the captured SessionService body read for its timeout
)

// secret is a credential held: the digest of a password, made once. It cannot be compared with ==; sameSecret is
// its only comparer.
type secret struct {
	d []byte
	// key is the password as IPMI needs it, zero for none. It is held with the digest so that neither outlives the other.
	key  rmcp.Key
	lost bool  // there was a key, or may have been, that a restore did not give back
	size uint8 // the bytes that IPMI gave it in, 16 or 20, and 0 for one that was not set over IPMI
}

func digested(s string) secret {
	d := sha256.Sum256([]byte(s))
	return secret{d: d[:]}
}

// sameSecret compares the digest given with held in constant time.
func sameSecret(given, held secret) bool {
	compared(held)
	return subtle.ConstantTimeCompare(given.d, held.d) == 1
}

// The labels that keep a session's token and id apart though both derive from one seed and counter.
const (
	tokenLabel   = "tyto session token"
	idLabel      = "tyto session id"
	unknownLabel = "tyto unknown user"
)

func derive(label string, seed []byte, n uint64) [32]byte {
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte(label))
	mac.Write([]byte{0})
	mac.Write(binary.BigEndian.AppendUint64(nil, n))
	var out [32]byte
	mac.Sum(out[:0])
	return out
}

// tokenMAC and idMAC derive the n-th session's token and id from the seed, each under its own label.
func tokenMAC(seed []byte, n uint64) [32]byte { return derive(tokenLabel, seed, n) }
func idMAC(seed []byte, n uint64) [32]byte    { return derive(idLabel, seed, n) }

// printed is mac as the family prints a token: its value as a number, in f.Length digits of f.Alphabet.
func printed(mac [32]byte, f profile.Token) string {
	n := new(big.Int).SetBytes(mac[:])
	base, digit := big.NewInt(int64(len(f.Alphabet))), new(big.Int)
	out := make([]byte, f.Length)
	for i := len(out) - 1; i >= 0; i-- {
		n.DivMod(n, base, digit)
		out[i] = f.Alphabet[digit.Int64()]
	}
	return string(out)
}

// The bits a printed token must carry: enough that it cannot be guessed, no more than the MAC holds.
const (
	minTokenBits = 96
	maxTokenBits = 256
)

// printable says whether f prints tokens a header carries plainly and a guesser cannot reach.
func printable(f profile.Token) bool {
	if len(f.Alphabet) < 2 || f.Length <= 0 {
		return false
	}
	for i := range len(f.Alphabet) {
		if c := f.Alphabet[i]; c <= ' ' || c > '~' || strings.IndexByte(f.Alphabet[i+1:], c) >= 0 {
			return false
		}
	}
	bits := float64(f.Length) * math.Log2(float64(len(f.Alphabet)))
	return bits >= minTokenBits && bits <= maxTokenBits
}

// plain says whether s holds no control character, so it can stand in a header or a log as it is.
func plain(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// credential says whether a user name or password is one an account could hold.
func credential(s string) bool {
	return s != "" && len(s) <= maxCredential && utf8.ValidString(s) && plain(s)
}

// parseBasic reads the value of an Authorization header carrying Basic credentials.
func parseBasic(value string) (user, password string, ok bool) {
	scheme, encoded, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(scheme, "Basic") || len(encoded) > base64.StdEncoding.EncodedLen(2*maxCredential+1) ||
		strings.ContainsAny(encoded, "\r\n") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return "", "", false
	}
	user, password, found = strings.Cut(string(raw), ":")
	if !found || !credential(user) || !credential(password) {
		return "", "", false
	}
	return user, password, true
}

// parseLogin reads a session create's body: an object holding UserName and Password, each once, beside nothing but
// an Id and a Token the service chooses for itself.
func parseLogin(body []byte) (user, password string, ok bool) {
	if len(body) > maxLogin {
		return "", "", false
	}
	ms, err := redfish.Members(body)
	if err != nil {
		return "", "", false
	}
	got := map[string]string{}
	for _, m := range ms {
		switch m.Name {
		case "Id", "Token":
		case "UserName", "Password":
			var s string
			if redfish.Strict(body[m.Value.Start:m.Value.End], maxLogin, &s) != nil || !credential(s) {
				return "", "", false
			}
			got[m.Name] = s
		default:
			return "", "", false
		}
	}
	if got["UserName"] == "" || got["Password"] == "" {
		return "", "", false
	}
	return got["UserName"], got["Password"], true
}
