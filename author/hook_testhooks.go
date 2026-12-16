// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"cmp"
	"context"

	"github.com/sineferro/tyto/testing/hooks"
)

func stepHook(ctx context.Context, step string) { hooks.ScaffoldStep(ctx, step) }

func signalBound() int { return cmp.Or(hooks.ScaffoldSignals(), maxSignals) }
