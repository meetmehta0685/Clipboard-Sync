// Package daemon runs a profile's sync engine, and lets the CLI and the tray
// app control it over a Unix socket.
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"github.com/meetmehta0685/Clipboard-Sync/internal/clipboard"
	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/engine"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/store"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport/lan"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport/relay"
)

// DefaultDir is the usual profile directory.
func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "clipsync"), nil
}

// socketPath is where the daemon for the profile in dir listens. The system
// limits such paths to about 100 bytes, so a long one is replaced with a hash
// in the temporary directory.
func socketPath(dir string) string {
	path := filepath.Join(dir, "clipsyncd.sock")
	if len(path) < 100 {
		return path
	}
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(os.TempDir(), "clipsyncd-"+hex.EncodeToString(sum[:8])+".sock")
}

type daemon struct {
	state   *config.State
	history *store.Store
	engine  *engine.Engine
	log     *slog.Logger
}

// Run syncs cb with the profile's group until ctx ends.
func Run(ctx context.Context, state *config.State, cb clipboard.Clipboard, log *slog.Logger) error {
	ln, err := listen(socketPath(state.Dir))
	if err != nil {
		return err
	}
	defer ln.Close()
	historyKey := crypto.Derive(state.Identity.Bytes(), "clipsync history", crypto.KeySize)
	history, err := store.Open(filepath.Join(state.Dir, "clips.db"), historyKey)
	if err != nil {
		return fmt.Errorf("open history: %w", err)
	}
	defer history.Close()

	d := &daemon{state: state, history: history, log: log}
	d.engine = engine.New(state, cb, history, d.connect, log)
	srv := &http.Server{Handler: d.handler()}
	defer srv.Close()
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			log.Error("control socket failed", "err", err)
		}
	}()
	log.Info("running", "device", state.DeviceID(), "name", state.Settings().Name, "profile", state.Dir)
	d.engine.Run(ctx)
	return nil
}

func listen(path string) (net.Listener, error) {
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, errors.New("clipsyncd is already running for this profile")
	}
	_ = os.Remove(path) // left behind by a crash
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (d *daemon) connect(key crypto.GroupKey) (ts []transport.Transport) {
	s := d.state.Settings()
	if s.LAN {
		ts = append(ts, lan.New(lan.Options{
			DeviceID: d.state.DeviceID(),
			Identity: d.state.Identity,
			Room:     key.Room(),
			PeerKey: func(id string) []byte {
				peer, _ := d.state.Device(id)
				return peer.Pub
			},
			Port: s.LANPort,
			Log:  d.log,
		}))
	}
	if s.Relay != "" {
		ts = append(ts, relay.New(s.Relay, func() *protocol.Hello { return d.hello(key) }, d.log))
	}
	return ts
}

func (d *daemon) hello(key crypto.GroupKey) *protocol.Hello {
	gen, seq := d.state.RelayCursor()
	return &protocol.Hello{Room: key.Room(), Gen: gen, Since: seq}
}

// removeDevice removes a device from the group. If there is a relay, it must
// have the new key for everyone else before this device switches to it.
func (d *daemon) removeDevice(ctx context.Context, id string) error {
	return d.engine.RemoveDevice(id, func(msgs []*protocol.Message) error {
		url := d.state.Settings().Relay
		if url == "" {
			return nil
		}
		conn, err := relay.Dial(ctx, url, d.hello(d.state.Group().Key))
		if err != nil {
			return fmt.Errorf("cannot reach the relay: %w", err)
		}
		for _, m := range msgs {
			err = errors.Join(err, conn.Send(ctx, m))
		}
		return errors.Join(err, conn.Close())
	})
}
