// SPDX-License-Identifier: BSD-3-Clause

// Package scan is the residual identifier scanner: it finds, in a string, the texts shaped like what the sanitizer must
// have replaced (MAC and IP addresses, UUIDs, hex and base64 runs, email addresses) and the credentials that say by their
// form what they are (crypt hashes, JSON web tokens), so the sanitizer and its verify step apply one definition of a
// leftover. It reports where and which matcher, and holds no policy on what to exempt.
package scan
