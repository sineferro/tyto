// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package m

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestRelease(t *testing.T) {}

func FuzzRelease(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }

func TestBoth(t *testing.T) {}

func Testify() {}

type rig struct{}

func (rig) TestMethod(t *testing.T) {}
