//go:build !linux && !(darwin && cgo)

package tray

import (
	"context"

	"github.com/madrazaldi/sluice/internal/app"
)

// Available reports whether this build has a tray. The macOS menu bar item needs
// cgo; builds without it, such as cross-compiled ones, run without an icon.
const Available = false

// Run waits until ctx is done.
func Run(ctx context.Context, _ *app.App, _ func()) { <-ctx.Done() }
