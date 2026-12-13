// SPDX-License-Identifier: BSD-3-Clause

// Package rules reads the rule files that class properties by name for the sanitizer, and combines them. A file is
// YAML, a SanitizerRules document whose rules each name an action: replace, with the identity class it draws values
// in, or keep, review or vocabulary. A file from a roost may only replace, so it can only make a run stricter.
package rules
