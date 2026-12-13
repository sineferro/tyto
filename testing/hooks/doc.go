// SPDX-License-Identifier: BSD-3-Clause

// Package hooks holds test hooks compiled only under the testhooks build tag.
//
// A package with a hook has hook.go, untagged, whose no-op or pass-through functions are what the release build
// calls and where each hook's contract is written, and hook_testhooks.go, tagged, whose bodies only forward here.
package hooks
