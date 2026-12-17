//go:build !windows

package cli

import "context"

// runTray: no tray icon outside Windows; the panel runs until Ctrl+C.
func runTray(ctx context.Context, _ *trayState) { <-ctx.Done() }
