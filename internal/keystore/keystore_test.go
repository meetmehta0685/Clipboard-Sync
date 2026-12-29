package keystore

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestOpen(t *testing.T) {
	keyring.MockInit()
	if _, ok := Open(t.TempDir(), false).(keychain); !ok {
		t.Error("ignored a working keychain")
	}

	dir := t.TempDir()
	keyring.MockInitWithError(errors.New("no keychain here"))
	if err := Open(dir, false).Set("identity", []byte("secret")); err != nil {
		t.Fatal(err)
	}
	keyring.MockInit() // now there is one
	if got, err := Open(dir, false).Get("identity"); err != nil || string(got) != "secret" {
		t.Errorf("lost the secrets in the file: %q, %v", got, err)
	}
}
