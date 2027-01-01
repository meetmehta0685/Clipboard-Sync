package daemon

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
	"github.com/meetmehta0685/Clipboard-Sync/internal/hub"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
)

// testDaemon is a daemon whose clipboard is a file.
type testDaemon struct {
	*Client
	t    *testing.T
	dir  string
	clip clipboard.File
}

func start(t *testing.T, name, relay string) testDaemon {
	t.Helper()
	dir := t.TempDir()
	state, err := config.Load(dir, keystore.File(filepath.Join(dir, "secrets.json")))
	if err != nil {
		t.Fatal(err)
	}
	// Stay off the network of whoever runs the tests.
	for key, value := range map[string]string{"name": name, "relay": relay, "lan": "false", "download_dir": filepath.Join(dir, "downloads")} {
		if err := state.Set(key, value); err != nil {
			t.Fatal(err)
		}
	}
	d := testDaemon{NewClient(dir), t, dir, clipboard.File(filepath.Join(dir, "clipboard.txt"))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- Run(ctx, state, d.clip, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	eventually(t, "the daemon to start", func() bool { return d.Call(t.Context(), "GET", "/status", nil, nil, nil) == nil })
	return d
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
	}
}

func (d testDaemon) call(method, path string, query url.Values, body string, out any) {
	d.t.Helper()
	if err := d.Call(d.t.Context(), method, path, query, strings.NewReader(body), out); err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
}

func (d testDaemon) status() (s Status) {
	d.t.Helper()
	d.call("GET", "/status", nil, "", &s)
	return s
}

func (d testDaemon) copyText(s string) {
	d.t.Helper()
	if err := os.WriteFile(string(d.clip), []byte(s), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

func (d testDaemon) has(s string) func() bool {
	return func() bool {
		c, _ := d.clip.Read()
		return string(c.Data) == s
	}
}

func (d testDaemon) invite(other testDaemon) {
	d.t.Helper()
	name, err := d.Invite(d.t.Context(), func(link string) error {
		return other.Call(d.t.Context(), "POST", "/join", url.Values{"link": {link}}, nil, nil)
	})
	if err != nil || name != other.status().Name {
		d.t.Fatalf("paired with %q, %v", name, err)
	}
	eventually(d.t, "both to connect", func() bool { return d.status().Transports["relay"] && other.status().Transports["relay"] })
}

func TestEndToEnd(t *testing.T) {
	srv := httptest.NewServer(hub.New())
	t.Cleanup(srv.Close)
	a, b, c := start(t, "a", srv.URL), start(t, "b", srv.URL), start(t, "c", srv.URL)
	a.invite(b)
	b.invite(c)
	eventually(t, "a to hear of c", func() bool { return a.status().Devices == 3 })

	events := make(chan engine.Event, 100)
	go func() {
		_ = b.Events(t.Context(), func(ev engine.Event) error { events <- ev; return nil })
	}()

	a.copyText("hello from a")
	eventually(t, "a's clip on b", b.has("hello from a"))
	eventually(t, "a's clip on c", c.has("hello from a"))
	c.call("POST", "/send", nil, "typed on c", nil)
	eventually(t, "c's text", a.has("typed on c"))

	a.call("POST", "/send", url.Values{"file": {"big.bin"}}, strings.Repeat("0123456789", 100_000), nil)
	eventually(t, "a's file", func() bool {
		b, _ := os.ReadFile(filepath.Join(b.dir, "downloads", "big.bin"))
		return len(b) == 1_000_000
	})
	for saved := false; !saved; {
		select {
		case ev := <-events:
			saved = strings.HasPrefix(ev.Text, "saved ")
		case <-time.After(10 * time.Second):
			t.Fatal("no event for the file")
		}
	}

	var items []HistoryItem
	b.call("GET", "/history", url.Values{"limit": {"10"}, "search": {"HELLO"}}, "", &items)
	if len(items) != 1 || items[0].Device != "a" || items[0].Preview != "hello from a" {
		t.Fatalf("history: %+v", items)
	}
	b.call("POST", "/copy", url.Values{"id": {items[0].ID}}, "", nil)
	if !b.has("hello from a")() {
		t.Fatal("copying from history did nothing")
	}

	b.call("DELETE", "/history", nil, "", nil)
	for cleared := false; !cleared; {
		select {
		case ev := <-events:
			cleared = ev.Text == "history cleared"
		case <-time.After(5 * time.Second):
			t.Fatal("the tray still shows the cleared history")
		}
	}

	a.call("DELETE", "/devices/"+c.status().Device, nil, "", nil)
	eventually(t, "b to get the new key", func() bool { return b.status().Devices == 2 && b.status().Transports["relay"] })
	eventually(t, "a to reconnect", func() bool { return a.status().Transports["relay"] })
	a.copyText("without c")
	eventually(t, "a clip under the new key", b.has("without c"))
	if c.has("without c")() || c.status().Devices != 3 {
		t.Fatal("c is still in the group")
	}
}

func TestSettingsAndErrors(t *testing.T) {
	d := start(t, "a", "")
	d.call("PUT", "/config/Name", url.Values{"value": {"renamed"}}, "", nil)
	if s := d.status(); s.Name != "renamed" {
		t.Errorf("name is %q", s.Name)
	}
	d.call("POST", "/pause", nil, "", nil)
	if !d.status().Paused {
		t.Error("not paused")
	}
	err := d.Call(t.Context(), "PUT", "/config/nope", url.Values{"value": {"1"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("setting something unknown: %v", err)
	}
	if _, err := d.Invite(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "relay") {
		t.Errorf("pairing without a relay: %v", err)
	}
	if _, err := listen(socketPath(d.dir)); err == nil {
		t.Error("started twice")
	}
	if err := NewClient(t.TempDir()).Call(t.Context(), "GET", "/status", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("without a daemon: %v", err)
	}
}
