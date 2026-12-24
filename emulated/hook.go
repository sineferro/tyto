// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package emulated

// seams are what a test of the package may set in a Config: none in a release.
type seams struct{}

func (*Controller) hookQueued(Word)   {}
func (*Controller) hookConsole(*ring) {}
func (*Controller) hookLosing()       {}
func (*Controller) hookClosing()      {}
func (*Controller) hookTellerGone()   {}
func (*Controller) hookAwaitTeller()  {}
func (*Controller) hookDraining()     {}
func (*Controller) hookAwaitRun()     {}
func (*Controller) hookHeld()         {}
func (*Controller) hookTurn()         {}
func (*Controller) hookReset()        {}
func (*Controller) hookRebuilt()      {}
func (*Controller) hookConfirm()      {}
func (*Controller) hookTimeSet()      {}
func (*Controller) hookPollWait()     {}
