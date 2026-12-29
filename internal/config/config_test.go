package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
)

func load(t *testing.T, dir string) *State {
	t.Helper()
	s, err := Load(dir, keystore.File(filepath.Join(dir, "secrets.json")))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStateSurvivesReload(t *testing.T) {
	dir := t.TempDir()
	s := load(t, dir)
	if err := errors.Join(s.Set("name", "laptop"), s.SetClock(9), s.SetRelayCursor("g", 5)); err != nil {
		t.Fatal(err)
	}
	r := load(t, dir)
	gen, seq := r.RelayCursor()
	if r.DeviceID() != s.DeviceID() || !r.Identity.Equal(s.Identity) || r.Group().Key.Room() != s.Group().Key.Room() ||
		r.Settings() != s.Settings() || r.Group().Clock != 9 || gen != "g" || seq != 5 {
		t.Fatal("state changed on reload")
	}
	if self, _ := r.Device(r.DeviceID()); self.Name != "laptop" {
		t.Fatalf("the group knows this device as %q", self.Name)
	}
}

// A locked keychain must not cost the device its group.
func TestMissingSecretsAreNotReplaced(t *testing.T) {
	dir := t.TempDir()
	load(t, dir)
	before, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	empty := keystore.File(filepath.Join(t.TempDir(), "secrets.json"))
	if _, err := Load(dir, empty); err == nil {
		t.Fatal("loaded without its secrets")
	}
	if _, err := empty.Get("identity"); !errors.Is(err, keystore.ErrNotFound) {
		t.Fatal("made up a new identity")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "config.json")); string(after) != string(before) {
		t.Fatal("config.json changed")
	}
}

func TestSet(t *testing.T) {
	s := load(t, t.TempDir())
	downloads := filepath.Join(t.TempDir(), "x y")
	for key, value := range map[string]string{"name": "123", "lan": "false", "lan_port": "4000", "history_days": "0", "relay": "https://relay.example/", "download_dir": downloads} {
		if err := s.Set(key, value); err != nil {
			t.Errorf("%s=%s: %v", key, value, err)
		}
	}
	got := s.Settings()
	if got.Name != "123" || got.LAN || got.LANPort != 4000 || got.HistoryDays != 0 || got.Relay != "https://relay.example" || got.DownloadDir != downloads {
		t.Errorf("got %+v", got)
	}
	for _, bad := range [][2]string{{"nope", "1"}, {"lan", "maybe"}, {"lan_port", "70000"}, {"history_limit", "-1"}, {"relay", "ws://x"}, {"relay", "x"}, {"download_dir", "clips"}, {"lan_port", `4000, "name": "x"`}} {
		if s.Set(bad[0], bad[1]) == nil {
			t.Errorf("accepted %s=%s", bad[0], bad[1])
		}
	}
	if s.Settings() != got {
		t.Error("a rejected value changed the settings")
	}
	if err := s.Set("relay", ""); err != nil {
		t.Error("cannot turn the relay off:", err)
	}
}

func TestAddDevicesKeepsNewest(t *testing.T) {
	s := load(t, t.TempDir())
	now := time.Now()
	add := func(name string, at time.Time, want bool) {
		t.Helper()
		if changed, err := s.AddDevices(Device{ID: "x", Name: name, Added: at}); err != nil || changed != want {
			t.Fatalf("changed %v, %v", changed, err)
		}
	}
	add("first", now, true)
	add("stale", now.Add(-time.Hour), false)
	add("first", now, false)
	add("renamed", now.Add(time.Hour), true)
	if d, _ := s.Device("x"); d.Name != "renamed" || len(s.Group().Devices) != 2 {
		t.Fatalf("got %+v", s.Group().Devices)
	}
}

func TestRenameAfterJoiningThroughAFastClock(t *testing.T) {
	s := load(t, t.TempDir())
	me, _ := s.Device(s.DeviceID())
	me.Added = time.Now().Add(time.Hour)
	if err := errors.Join(s.JoinGroup(Group{Key: crypto.NewGroupKey(), Devices: []Device{me}}), s.Set("name", "new")); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Device(me.ID); d.Name != "new" {
		t.Errorf("the group still says %q", d.Name)
	}
}

func TestRelayCursor(t *testing.T) {
	s := load(t, t.TempDir())
	for _, step := range []struct {
		gen       string
		seq, want uint64
	}{{"a", 5, 5}, {"a", 3, 5}, {"b", 1, 1}} {
		if err := s.SetRelayCursor(step.gen, step.seq); err != nil {
			t.Fatal(err)
		}
		if gen, seq := s.RelayCursor(); gen != step.gen || seq != step.want {
			t.Fatalf("after %+v: %s %d", step, gen, seq)
		}
	}
}

func TestLeaveGroup(t *testing.T) {
	s := load(t, t.TempDir())
	if err := s.JoinGroup(Group{Key: crypto.NewGroupKey(), Devices: []Device{s.self(), {ID: "x"}}}); err != nil {
		t.Fatal(err)
	}
	old := s.Group()
	if err := s.LeaveGroup(); err != nil {
		t.Fatal(err)
	}
	if g := s.Group(); g.Key.Room() == old.Key.Room() || len(g.Devices) != 1 || g.Devices[0].ID != s.DeviceID() {
		t.Fatalf("got %+v", g)
	}
}
