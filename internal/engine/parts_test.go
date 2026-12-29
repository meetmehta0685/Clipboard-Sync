package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

func TestWatcher(t *testing.T) {
	cb := &memory{}
	w := watcher{cb: cb, count: -1}
	poll := func(want string) {
		t.Helper()
		c, ok, err := w.poll()
		if err != nil || ok != (want != "") || (ok && string(c.Data) != want) {
			t.Fatalf("got %q, %v, %v, want %q", c.Data, ok, err, want)
		}
	}
	poll("")
	cb.copyText("one")
	poll("one")
	poll("")
	cb.copyText(" \n")
	poll("")

	if err := w.write(text("synced")); err != nil {
		t.Fatal(err)
	}
	poll("")
	cb.copyText("synced") // some apps write back what they see
	poll("")
	cb.copyText("two")
	poll("two")
	cb.copyText("synced")
	poll("synced")

	// A failed read is tried again.
	cb.copyText("three")
	cb.err = errors.New("busy")
	if _, ok, err := w.poll(); ok || err == nil {
		t.Fatal("read a busy clipboard")
	}
	cb.err = nil
	poll("three")
}

func TestBlocked(t *testing.T) {
	filtering := config.Settings{SyncImages: true, FilterSecrets: true}
	for _, c := range []struct {
		name     string
		content  clipboard.Content
		settings config.Settings
		blocked  bool
	}{
		{"text", text("hello world"), filtering, false},
		{"concealed", clipboard.Content{Type: protocol.Text, Data: []byte("hunter2"), Concealed: true}, config.Settings{}, true},
		{"too large", text(strings.Repeat("x", protocol.MaxClipSize+1)), config.Settings{}, true},
		{"image", clipboard.Content{Type: protocol.Image, Data: []byte{1}}, filtering, false},
		{"image, off", clipboard.Content{Type: protocol.Image, Data: []byte{1}}, config.Settings{}, true},
		{"AWS key", text("key AKIAIOSFODNN7EXAMPLE here"), filtering, true},
		{"AWS key, filter off", text("key AKIAIOSFODNN7EXAMPLE here"), config.Settings{}, false},
		{"private key", text("-----BEGIN OPENSSH PRIVATE KEY-----"), filtering, true},
		{"secret far down", text(strings.Repeat("x ", 100_000) + "AKIAIOSFODNN7EXAMPLE"), filtering, true},
		{"card", text("4111 1111 1111 1111"), filtering, true},
		{"card with expiry and code", text("4111 1111 1111 1111 12/27 123"), filtering, true},
		{"card after a number", text("2 4111111111111111 123"), filtering, true},
		{"card after a year", text("2027 4111 1111 1111 1111"), filtering, true},
		{"15-digit card", text("3782 822463 10005"), filtering, true},
		{"card with a typo", text("4111 1111 1111 1112"), filtering, false},
		{"phone number", text("call 555-123-4567"), filtering, false},
	} {
		if reason := blocked(c.content, c.settings); (reason != "") != c.blocked {
			t.Errorf("%s: %q", c.name, reason)
		}
	}
}

func TestSaveIn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	for _, c := range [][2]string{
		{"a.txt", "a.txt"},
		{"a.txt", "a (1).txt"},
		{"a.txt", "a (2).txt"},
		{"../../etc/evil", "evil"},
		{`..\..\win.ini`, "win.ini"},
		{"/abs", "abs"},
		{"What is \"X\"?.pdf", "What is _X__.pdf"},
		{"..", "clip"},
		{"", "clip (1)"},
	} {
		path, err := saveIn(dir, c[0], []byte(c[0]))
		if err != nil || path != filepath.Join(dir, c[1]) {
			t.Errorf("%q: saved as %q, %v", c[0], path, err)
			continue
		}
		if b, _ := os.ReadFile(path); string(b) != c[0] {
			t.Errorf("%q: wrong contents", c[0])
		}
	}
}
