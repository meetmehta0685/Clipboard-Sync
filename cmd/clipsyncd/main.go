// Command clipsyncd is the desktop daemon, and the command line that controls
// it.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mdp/qrterminal/v3"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/daemon"
	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
)

const usage = `clipsyncd: end-to-end encrypted clipboard sync

Usage: clipsyncd [flags] <command>

  run                    sync until stopped; the other commands need it running
  status                 show what is connected
  watch                  print clips as they come and go
  pause, resume          stop or resume sending what you copy

  history [-n N] [TEXT]  list recent clips, or those that contain TEXT
  copy ID                put a clip from history back on the clipboard
  send [FILE]            send a file, or text from standard input
  clear                  delete the history on this device

  pair                   show a link that adds a device
  join LINK              join the group of the device that shows LINK
  devices                list the group's devices
  remove DEVICE          remove a device and change the group's key
  leave                  leave the group

  config [KEY VALUE]     show the settings or change one

Flags:
`

func main() {
	defaultDir, dirErr := daemon.DefaultDir()
	home := flag.String("home", defaultDir, "profile `directory`")
	fileKeys := flag.Bool("file-keystore", false, "run: keep keys in a file instead of the OS keychain")
	clipFile := flag.String("clipboard-file", "", "run: use a text `file` as the clipboard")
	verbose := flag.Bool("v", false, "run: log more")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second signal kills
	dir, err := filepath.Abs(*home)
	if *home == "" {
		err = dirErr
	}
	if err == nil {
		if flag.Arg(0) == "run" {
			err = run(ctx, dir, *fileKeys, *clipFile, *verbose)
		} else {
			err = cli{daemon.NewClient(dir)}.command(ctx, flag.Arg(0), flag.Args()[1:])
		}
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "clipsyncd:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir string, fileKeys bool, clipFile string, verbose bool) error {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	state, err := config.Load(dir, keystore.Open(dir, fileKeys))
	if err != nil {
		return err
	}
	var cb clipboard.Clipboard = clipboard.File(clipFile)
	if clipFile == "" {
		if cb, err = clipboard.System(); err != nil {
			return err
		}
	}
	return daemon.Run(ctx, state, cb, log)
}

type cli struct{ api *daemon.Client }

func (c cli) command(ctx context.Context, name string, args []string) error {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	switch {
	case name == "status" && len(args) == 0:
		return c.status(ctx)
	case name == "watch" && len(args) == 0:
		return c.api.Events(ctx, func(ev engine.Event) error {
			fmt.Printf("%s  %-8s  %s\n", time.Now().Format(time.TimeOnly), ev.Type, ev.Text)
			return nil
		})
	case (name == "pause" || name == "resume" || name == "leave") && len(args) == 0:
		return c.api.Call(ctx, "POST", "/"+name, nil, nil, nil)
	case name == "history":
		return c.history(ctx, args)
	case name == "copy" && len(args) == 1:
		return c.api.Call(ctx, "POST", "/copy", url.Values{"id": {arg}}, nil, nil)
	case name == "send" && len(args) <= 1:
		return c.send(ctx, arg)
	case name == "clear" && len(args) == 0:
		return c.api.Call(ctx, "DELETE", "/history", nil, nil, nil)
	case name == "pair" && len(args) == 0:
		return c.pair(ctx)
	case name == "join" && len(args) == 1:
		var inviter string
		if err := c.api.Call(ctx, "POST", "/join", url.Values{"link": {arg}}, nil, &inviter); err != nil {
			return err
		}
		fmt.Printf("Joined %s's group.\n", inviter)
		return nil
	case name == "devices" && len(args) == 0:
		return c.devices(ctx)
	case name == "remove" && len(args) == 1:
		return c.remove(ctx, arg)
	case name == "config" && len(args) == 0:
		var s config.Settings
		if err := c.api.Call(ctx, "GET", "/config", nil, nil, &s); err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(s)
	case name == "config" && len(args) == 2:
		return c.api.Call(ctx, "PUT", "/config/"+url.PathEscape(arg), url.Values{"value": {args[1]}}, nil, nil)
	}
	flag.Usage()
	return fmt.Errorf("cannot run %q", strings.Join(append([]string{name}, args...), " "))
}

func (c cli) status(ctx context.Context) error {
	var s daemon.Status
	if err := c.api.Call(ctx, "GET", "/status", nil, nil, &s); err != nil {
		return err
	}
	state := "syncing"
	if s.Paused {
		state = "paused"
	}
	fmt.Printf("%s is %s\n", s.Name, state)
	fmt.Printf("  group:  %d devices, key %d\n", s.Devices, s.Epoch)
	for _, name := range slices.Sorted(maps.Keys(s.Transports)) {
		connection := "not connected"
		if s.Transports[name] {
			connection = "connected"
		}
		if name == "relay" {
			connection += " (" + s.Relay + ")"
		}
		fmt.Printf("  %-7s %s\n", name+":", connection)
	}
	if s.Skipped > 0 {
		fmt.Printf("  kept back %d clips that looked secret or were too large\n", s.Skipped)
	}
	return nil
}

func (c cli) history(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("history", flag.ExitOnError)
	n := flags.Int("n", 20, "how many clips to show")
	_ = flags.Parse(args) // exits on error
	var items []daemon.HistoryItem
	query := url.Values{"limit": {fmt.Sprint(*n)}, "search": {strings.Join(flags.Args(), " ")}}
	if err := c.api.Call(ctx, "GET", "/history", query, nil, &items); err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, it := range items {
		fmt.Fprintf(w, "%.8s\t%s\t%s\t%s\n", it.ID, it.Created.Format("Jan 02 15:04"), cmp.Or(it.Device, "(removed)"), it.Preview)
	}
	return w.Flush()
}

func (c cli) send(ctx context.Context, path string) error {
	body, query := io.Reader(os.Stdin), url.Values{}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		body = f
		query.Set("file", filepath.Base(path))
	}
	return c.api.Call(ctx, "POST", "/send", query, body, nil)
}

func (c cli) pair(ctx context.Context) error {
	name, err := c.api.Invite(ctx, func(link string) error {
		fmt.Print("Scan this with your phone:\n\n")
		qrterminal.GenerateHalfBlock(link, qrterminal.L, os.Stdout)
		fmt.Printf("\nor run this on the other computer:\n\n  clipsyncd join '%s'\n\nWaiting for it (Ctrl-C to cancel)...\n", link)
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("Paired with %s.\n", name)
	return nil
}

func (c cli) devices(ctx context.Context) error {
	var devices []config.Device
	var s daemon.Status
	if err := errors.Join(c.api.Call(ctx, "GET", "/devices", nil, nil, &devices), c.api.Call(ctx, "GET", "/status", nil, nil, &s)); err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, d := range devices {
		note := ""
		if d.ID == s.Device {
			note = "(this device)"
		}
		fmt.Fprintf(w, "%.8s\t%s\t%s\t%s\n", d.ID, d.Name, d.Added.Format(time.DateOnly), note)
	}
	return w.Flush()
}

func (c cli) remove(ctx context.Context, which string) error {
	var devices []config.Device
	if err := c.api.Call(ctx, "GET", "/devices", nil, nil, &devices); err != nil {
		return err
	}
	devices = slices.DeleteFunc(devices, func(d config.Device) bool {
		return !strings.HasPrefix(d.ID, which) && !strings.EqualFold(d.Name, which)
	})
	if len(devices) != 1 {
		return fmt.Errorf("%d devices match %q", len(devices), which)
	}
	if err := c.api.Call(ctx, "DELETE", "/devices/"+url.PathEscape(devices[0].ID), nil, nil, nil); err != nil {
		return err
	}
	fmt.Printf("Removed %s.\n", devices[0].Name)
	return nil
}
