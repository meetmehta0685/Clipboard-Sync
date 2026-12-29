// Package config persists a device's settings, its group and its place in the
// clip stream. The identity and group keys live in the keystore; everything
// else is in config.json.
package config

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/keystore"
)

// Device is a member of a group.
type Device struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Pub   []byte    `json:"pub"`
	Added time.Time `json:"added"`
}

// Group is everything a device needs to be a member. It is what pairing and
// rekeying send, sealed to one device.
type Group struct {
	Key     crypto.GroupKey `json:"key"`
	Epoch   int             `json:"epoch"` // grows with every key rotation
	Devices []Device        `json:"devices"`
}

// Settings are the options a user can change.
type Settings struct {
	Name          string `json:"name"`
	Relay         string `json:"relay"` // http(s) URL, or empty for LAN only
	LAN           bool   `json:"lan"`
	LANPort       uint16 `json:"lan_port"` // 0 picks a free port
	SyncImages    bool   `json:"sync_images"`
	FilterSecrets bool   `json:"filter_secrets"`
	HistoryLimit  uint   `json:"history_limit"` // clips to keep, 0 for no limit
	HistoryDays   uint   `json:"history_days"`  // days to keep them, 0 for no limit
	DownloadDir   string `json:"download_dir"`
}

func defaults() Settings {
	name, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	return Settings{
		Name:          name,
		Relay:         "http://localhost:8787",
		LAN:           true,
		SyncImages:    true,
		FilterSecrets: true,
		HistoryLimit:  500,
		HistoryDays:   7,
		DownloadDir:   filepath.Join(home, "Downloads", "ClipSync"),
	}
}

// file is config.json.
type file struct {
	DeviceID string   `json:"device_id"`
	Settings Settings `json:"settings"`
	Epoch    int      `json:"epoch"`
	Devices  []Device `json:"devices"`
	Clock    int64    `json:"clock"` // highest Lamport time seen
	// The last relay message processed; see protocol.Hello.
	RelayGen string `json:"relay_gen"`
	RelaySeq uint64 `json:"relay_seq"`
}

// Names of the secrets in the keystore.
const (
	identitySecret = "identity"
	groupSecret    = "group-key"
)

// State is a loaded profile. It is safe for concurrent use.
type State struct {
	Dir      string
	Identity *ecdh.PrivateKey
	keys     keystore.Store

	mu   sync.Mutex
	file file
	key  crypto.GroupKey
}

// Load opens the profile in dir, creating one with a new identity and a group
// of its own if there is none.
func Load(dir string, keys keystore.Store) (*State, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &State{Dir: dir, keys: keys, file: file{Settings: defaults()}}
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return s, s.create()
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.file); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path(), err)
	}
	// Never replace missing secrets: the keychain may just be locked, and new
	// ones would throw this device out of its group.
	identity, err := s.secret(identitySecret)
	if err != nil {
		return nil, err
	}
	if s.Identity, err = ecdh.X25519().NewPrivateKey(identity); err != nil {
		return nil, err
	}
	s.key, err = s.secret(groupSecret)
	return s, err
}

func (s *State) secret(name string) ([]byte, error) {
	b, err := s.keys.Get(name)
	if err == nil && len(b) != crypto.KeySize {
		err = errors.New("wrong size")
	}
	if err != nil {
		return nil, fmt.Errorf("read %s from the keystore: %w (if it is gone for good, delete %s and pair again)", name, err, s.Dir)
	}
	return b, nil
}

func (s *State) create() error {
	s.Identity = crypto.NewIdentity()
	if err := s.keys.Set(identitySecret, s.Identity.Bytes()); err != nil {
		return err
	}
	s.file.DeviceID = rand.Text()
	return s.LeaveGroup()
}

func (s *State) path() string { return filepath.Join(s.Dir, "config.json") }

// save writes config.json. The caller holds mu.
func (s *State) save() error {
	b, err := json.MarshalIndent(s.file, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path())
}

// DeviceID returns this device's ID.
func (s *State) DeviceID() string { return s.file.DeviceID }

// Settings returns the current settings.
func (s *State) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Settings
}

// Set changes the setting with the given JSON name.
func (s *State) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.file.Settings
	quoted, _ := json.Marshal(value)
	// Try the value as JSON for numbers and booleans, then as a string.
	if next.decode(key, value) != nil {
		if err := next.decode(key, string(quoted)); err != nil {
			return err
		}
	}
	if next.Relay = strings.TrimSuffix(next.Relay, "/"); next.Relay != "" {
		u, err := url.Parse(next.Relay)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("relay must be an http:// or https:// URL")
		}
	}
	s.file.Settings = next
	if key == "name" {
		s.upsert(s.self())
	}
	return s.save()
}

func (s *Settings) decode(key, value string) error {
	next := *s
	dec := json.NewDecoder(strings.NewReader(fmt.Sprintf("{%q: %s}", key, value)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return err
	}
	*s = next
	return nil
}

// Group returns the current group.
func (s *State) Group() Group {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Group{Key: s.key, Epoch: s.file.Epoch, Devices: slices.Clone(s.file.Devices)}
}

// Device looks up a member of the group.
func (s *State) Device(id string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.file.Devices, func(d Device) bool { return d.ID == id })
	if i < 0 {
		return Device{}, false
	}
	return s.file.Devices[i], true
}

// self describes this device as of now.
func (s *State) self() Device {
	return Device{ID: s.file.DeviceID, Name: s.file.Settings.Name, Pub: s.Identity.PublicKey().Bytes(), Added: time.Now().UTC()}
}

// upsert adds a device, or updates it if d is newer than what is known.
func (s *State) upsert(d Device) (changed bool) {
	i := slices.IndexFunc(s.file.Devices, func(x Device) bool { return x.ID == d.ID })
	switch {
	case i < 0:
		s.file.Devices = append(s.file.Devices, d)
	case d.Added.After(s.file.Devices[i].Added):
		s.file.Devices[i] = d
	default:
		return false
	}
	return true
}

// AddDevices merges devices into the group and reports whether anything
// changed. Removing one takes a new group key instead.
func (s *State) AddDevices(devices ...Device) (changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range devices {
		changed = s.upsert(d) || changed
	}
	if !changed {
		return false, nil
	}
	return true, s.save()
}

// JoinGroup replaces this device's group with g, which must include it.
func (s *State) JoinGroup(g Group) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.join(g)
}

// LeaveGroup moves this device to a new group of its own.
func (s *State) LeaveGroup() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.join(Group{Key: crypto.NewGroupKey(), Epoch: 1, Devices: []Device{s.self()}})
}

func (s *State) join(g Group) error {
	if len(g.Key) != crypto.KeySize {
		return errors.New("malformed group key")
	}
	if err := s.keys.Set(groupSecret, g.Key); err != nil {
		return err
	}
	s.key = g.Key
	s.file.Epoch = g.Epoch
	s.file.Devices = slices.Clone(g.Devices)
	return s.save()
}

// Clock returns the highest Lamport time recorded.
func (s *State) Clock() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Clock
}

// SetClock records a Lamport time.
func (s *State) SetClock(clock int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.file.Clock = clock
	return s.save()
}

// RelayCursor returns the last relay message processed.
func (s *State) RelayCursor() (gen string, seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.RelayGen, s.file.RelaySeq
}

// SetRelayCursor records a processed relay message. It never moves backwards
// within a generation.
func (s *State) SetRelayCursor(gen string, seq uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen == s.file.RelayGen && seq <= s.file.RelaySeq {
		return nil
	}
	s.file.RelayGen, s.file.RelaySeq = gen, seq
	return s.save()
}
