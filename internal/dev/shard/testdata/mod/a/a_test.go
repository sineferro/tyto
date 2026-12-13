// SPDX-License-Identifier: BSD-3-Clause

package a

import (
	"os"
	"testing"
)

func TestOne(t *testing.T) { t.Logf("pid=%d", os.Getpid()) }

func TestTwo(t *testing.T) {
	t.Logf("pid=%d", os.Getpid())
	t.Run("sub", func(t *testing.T) {})
}

func TestThree(t *testing.T) { t.Logf("pid=%d", os.Getpid()) }

func TestThreeMore(t *testing.T) { t.Logf("pid=%d", os.Getpid()) }

func TestSkipped(t *testing.T) { t.Skip("on purpose") }
