// Package keystore keeps a profile's secrets in the OS keychain, or in a file
// only the user can read where there is no keychain (headless Linux, CI).
package keystore

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/zalando/go-keyring"
)

// ErrNotFound is returned for a missing secret.
var ErrNotFound = errors.New("secret not found")

// Store holds secrets by name.
type Store interface {
	Get(name string) ([]byte, error)
	Set(name string, value []byte) error
}

// Open returns the store for the profile in dir. A profile that has a secrets
// file keeps using it, so a keychain that comes and goes can't split the
// profile's secrets between two places.
func Open(dir string, forceFile bool) Store {
	f := File(filepath.Join(dir, "secrets.json"))
	if _, err := os.Stat(string(f)); err == nil || forceFile {
		return f
	}
	k := keychain{dir}
	if _, err := k.Get("probe"); err != nil && !errors.Is(err, ErrNotFound) {
		return f
	}
	return k
}

type keychain struct{ dir string }

func (k keychain) Get(name string) ([]byte, error) {
	s, err := keyring.Get("clipsync", filepath.Join(k.dir, name))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(s)
}

func (k keychain) Set(name string, value []byte) error {
	return keyring.Set("clipsync", filepath.Join(k.dir, name), base64.StdEncoding.EncodeToString(value))
}

// File is the path of a JSON file of secrets.
type File string

func (f File) load() (map[string][]byte, error) {
	secrets := map[string][]byte{}
	b, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return secrets, nil
	}
	if err != nil {
		return nil, err
	}
	return secrets, json.Unmarshal(b, &secrets)
}

func (f File) Get(name string) ([]byte, error) {
	secrets, err := f.load()
	if err != nil {
		return nil, err
	}
	v, ok := secrets[name]
	if !ok {
		return nil, ErrNotFound
	}
	return v, nil
}

func (f File) Set(name string, value []byte) error {
	secrets, err := f.load()
	if err != nil {
		return err
	}
	secrets[name] = value
	b, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	tmp := string(f) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, string(f))
}
