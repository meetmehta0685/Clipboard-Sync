// Command clipsync-tray is a menu bar or system tray app for a running
// clipsyncd.
package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"html/template"
	"image/color"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"rsc.io/qr"

	"github.com/meetmehta0685/Clipboard-Sync/internal/daemon"
	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
)

const (
	recentClips = 8
	pollEvery   = 3 * time.Second
)

func main() {
	defaultDir, _ := daemon.DefaultDir()
	home := flag.String("home", defaultDir, "profile `directory` of the daemon")
	flag.Parse()
	dir, err := filepath.Abs(*home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clipsync-tray:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	t := &tray{ctx: ctx, api: daemon.NewClient(dir)}
	context.AfterFunc(ctx, systray.Quit)
	systray.Run(t.ready, func() {
		stop()
		t.pairing.Wait()
	})
}

type tray struct {
	ctx     context.Context
	api     *daemon.Client
	pairing sync.WaitGroup

	status, pause, pair *systray.MenuItem
	recent              []*systray.MenuItem

	mu        sync.Mutex
	recentIDs []string // of the clips shown in recent
}

func (t *tray) ready() {
	blue := icon(color.NRGBA{0x1e, 0x36, 0x87, 0xff})
	if runtime.GOOS == "windows" {
		blue = ico(blue)
	}
	systray.SetTemplateIcon(icon(color.NRGBA{A: 0xff}), blue) // macOS tints the first one

	t.status = systray.AddMenuItem("Connecting…", "")
	t.status.Disable()
	systray.AddSeparator()
	t.pause = systray.AddMenuItemCheckbox("Pause", "Stop sending what you copy", false)
	recent := systray.AddMenuItem("Recent clips", "Click one to copy it again")
	for i := range recentClips {
		item := recent.AddSubMenuItem("", "")
		item.Hide()
		t.recent = append(t.recent, item)
		onClick(item, func() { t.copy(i) })
	}
	t.pair = systray.AddMenuItem("Pair a device…", "Show a code for your phone or another computer")
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit", "Sync goes on without this menu")

	onClick(t.pause, t.togglePause)
	onClick(t.pair, func() { t.pairing.Go(t.pairDevice) })
	onClick(quit, systray.Quit)
	go func() {
		for {
			t.showStatus()
			time.Sleep(pollEvery)
		}
	}()
	go func() {
		for {
			t.showRecent()
			_ = t.api.Events(t.ctx, func(engine.Event) error {
				t.showRecent()
				return nil
			})
			time.Sleep(pollEvery) // the daemon isn't running
		}
	}()
}

func onClick(item *systray.MenuItem, f func()) {
	go func() {
		for range item.ClickedCh {
			f()
		}
	}()
}

func (t *tray) showStatus() {
	var s daemon.Status
	if err := t.api.Call(t.ctx, "GET", "/status", nil, nil, &s); err != nil {
		t.status.SetTitle("clipsyncd is not running")
		return
	}
	connected := slices.Sorted(maps.Keys(s.Transports))
	connected = slices.DeleteFunc(connected, func(name string) bool { return !s.Transports[name] })
	text := "Not connected"
	if len(connected) > 0 {
		text = "Connected via " + strings.Join(connected, " and ")
	}
	t.status.SetTitle(fmt.Sprintf("%s · %d devices", text, s.Devices))
	if s.Paused {
		t.pause.Check()
	} else {
		t.pause.Uncheck()
	}
}

func (t *tray) showRecent() {
	var items []daemon.HistoryItem
	if err := t.api.Call(t.ctx, "GET", "/history", url.Values{"limit": {fmt.Sprint(recentClips)}}, nil, &items); err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recentIDs = nil
	for i, slot := range t.recent {
		if i >= len(items) {
			slot.Hide()
			continue
		}
		title := []rune(items[i].Preview)
		if len(title) > 48 {
			title = append(title[:47], '…')
		}
		slot.SetTitle(string(title))
		slot.Show()
		t.recentIDs = append(t.recentIDs, items[i].ID)
	}
}

func (t *tray) copy(i int) {
	t.mu.Lock()
	ids := t.recentIDs
	t.mu.Unlock()
	if i >= len(ids) {
		return // the history was just cleared
	}
	if err := t.api.Call(t.ctx, "POST", "/copy", url.Values{"id": {ids[i]}}, nil, nil); err != nil {
		fmt.Fprintln(os.Stderr, "clipsync-tray: cannot copy:", err)
	}
}

func (t *tray) togglePause() {
	path := "/pause"
	if t.pause.Checked() {
		path = "/resume"
	}
	_ = t.api.Call(t.ctx, "POST", path, nil, nil, nil) // the menu shows what came of it
	t.showStatus()
}

// pairDevice shows the pairing link in the browser until a device has used it.
func (t *tray) pairDevice() {
	t.pair.Disable()
	defer t.pair.Enable()
	title := "Pair a device…"
	page := ""
	_, err := t.api.Invite(t.ctx, func(link string) (err error) {
		if page, err = writePairPage(link); err != nil {
			return err
		}
		return openBrowser(page)
	})
	if page != "" {
		os.Remove(page)
	}
	if err != nil {
		title += " (failed: " + err.Error() + ")"
	}
	t.pair.SetTitle(title)
}

var pairPage = template.Must(template.New("pair").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<title>Pair a device · ClipSync</title>
<style>
body { max-width: 420px; margin: 10vh auto; padding: 0 16px; text-align: center; font: 16px/1.5 system-ui, sans-serif; background: #f2f4f5; color: #1e3687 }
img { width: 280px; image-rendering: pixelated }
code { display: block; padding: 12px; background: #e4e9ee; border-radius: 8px; font-size: 12px; word-break: break-all; text-align: left }
</style>
<h1>Pair a device</h1>
<img src="data:image/png;base64,{{.QR}}" alt="QR code with the pairing link">
<p>Scan this with your phone, or run this on the other computer:</p>
<code>clipsyncd join '{{.Link}}'</code>
<p>It works once, within 10 minutes.</p>
</html>`))

func writePairPage(link string) (path string, err error) {
	code, err := qr.Encode(link, qr.L)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "clipsync-pair-*.html")
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.Name(), pairPage.Execute(f, map[string]string{"QR": base64.StdEncoding.EncodeToString(code.PNG()), "Link": link})
}

func openBrowser(path string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", path).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", path).Start()
	default:
		return exec.Command("xdg-open", path).Start()
	}
}
