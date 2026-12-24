// SPDX-License-Identifier: BSD-3-Clause

// Package identity classifies identifiers and derives HMAC pseudonyms.
//
// It owns the vocabulary of classes. The table in classes.go lists each class once, with how a value is written, how its
// pseudonym is drawn, and what a pseudonym of it looks like. The table of package facts, below this one, holds how short a
// value is no identifier, whether a map carries it, and which scan shapes find it. A fact belongs in one of the two when it
// is about the class, even if one consumer alone reads it; what a consumer does with a class is that consumer's behaviour
// and stays there, in a map over Classes that a test holds complete. A class not in the table is refused: Parse for a text
// from outside, and a panic for anything else. A class is added by its constant, its entry in each table, a draw function
// and the rule files that name properties of it.
package identity
