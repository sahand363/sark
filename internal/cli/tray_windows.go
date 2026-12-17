//go:build windows

package cli

import (
	"context"
	"io/fs"
	"time"

	"fyne.io/systray"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/web"
)

// runTray shows the tray icon (Open panel / node status / Quit) and blocks
// until Quit or ctx ends. fyne.io/systray is pure Go on Windows (no cgo).
func runTray(ctx context.Context, t *trayState) {
	systray.Run(func() {
		if ico, err := fs.ReadFile(web.FS, "static/favicon.ico"); err == nil {
			systray.SetIcon(ico)
		}
		systray.SetTitle(app.Name)
		systray.SetTooltip(app.Name + " " + app.Version)
		open := systray.AddMenuItem("Open panel", "Open the sark panel in the browser")
		status := systray.AddMenuItem(NodeLabel(t.nodeStatus()), "Link to the online sark server (Settings > Online server)")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "Stop sark")
		systray.SetOnTapped(t.open)
		go func() {
			tick := time.NewTicker(3 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-open.ClickedCh:
					t.open()
				case <-status.ClickedCh:
					t.open()
				case <-tick.C:
					status.SetTitle(NodeLabel(t.nodeStatus()))
				case <-quit.ClickedCh:
					t.quit()
					systray.Quit()
					return
				case <-ctx.Done():
					systray.Quit()
					return
				}
			}
		}()
	}, func() { t.quit() })
}
