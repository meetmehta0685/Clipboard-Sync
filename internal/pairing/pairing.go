// Package pairing adds a device to a group.
//
// A member shows a link, usually as a QR code, with its public key and a
// one-time code. The new device scans it and both meet in a relay room named
// after the code. There the new device introduces itself, encrypted with the
// code, and gets back the group, sealed to its public key.
//
// The relay never sees the code, so it can't pose as either side.
package pairing

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/config"
	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport/relay"
)

const codeSize = 16

// invite is what the link says.
type invite struct {
	relay string
	name  string // of the inviter
	key   []byte // the inviter's public key
	code  []byte
}

// link puts the invite in the fragment of the relay's URL. The relay serves
// the phone app there, and browsers don't send it the fragment.
func (i invite) link() string {
	enc := base64.RawURLEncoding.EncodeToString
	return i.relay + "/#" + url.Values{"name": {i.name}, "key": {enc(i.key)}, "code": {enc(i.code)}}.Encode()
}

func parseLink(link string) (invite, error) {
	base, fragment, _ := strings.Cut(strings.TrimSpace(link), "/#")
	v, err := url.ParseQuery(fragment)
	i := invite{relay: base, name: v.Get("name")}
	var errKey, errCode error
	i.key, errKey = base64.RawURLEncoding.DecodeString(v.Get("key"))
	i.code, errCode = base64.RawURLEncoding.DecodeString(v.Get("code"))
	if errors.Join(err, errKey, errCode) != nil || len(i.key) != crypto.KeySize || len(i.code) != codeSize {
		return invite{}, errors.New("that is not a complete pairing link")
	}
	return i, nil
}

func (i invite) joinKey() []byte { return crypto.Derive(i.code, "clipsync join", crypto.KeySize) }

// welcomeContext ties the reply to this invite, so an earlier one can't be
// replayed.
func (i invite) welcomeContext() string { return "clipsync welcome " + hex.EncodeToString(i.code) }

func (i invite) dial(ctx context.Context) (*relay.Conn, error) {
	room := hex.EncodeToString(crypto.Derive(i.code, "clipsync pairing room", 16))
	conn, err := relay.Dial(ctx, i.relay, &protocol.Hello{Room: room})
	if err != nil {
		return nil, fmt.Errorf("cannot reach the relay: %w", err)
	}
	return conn, nil
}

// Invite waits for one new device and adds it to this device's group. It
// calls show with the link once the relay is ready for the other device.
func Invite(ctx context.Context, state *config.State, show func(link string)) (config.Device, error) {
	inv := invite{
		relay: state.Settings().Relay,
		name:  state.Settings().Name,
		key:   state.Identity.PublicKey().Bytes(),
		code:  make([]byte, codeSize),
	}
	_, _ = rand.Read(inv.code) // never fails
	if inv.relay == "" {
		return config.Device{}, errors.New("pairing needs a relay; set one with `clipsyncd config relay <url>`")
	}
	conn, err := inv.dial(ctx)
	if err != nil {
		return config.Device{}, err
	}
	defer conn.Close()
	for {
		m, err := conn.Recv(ctx)
		if err != nil {
			return config.Device{}, err
		}
		if m.Ready {
			show(inv.link())
		}
		if m.Join == nil {
			continue
		}
		var d config.Device
		b, err := crypto.Open(inv.joinKey(), m.Join, nil)
		if err != nil {
			continue // it doesn't know the code
		}
		if err := json.Unmarshal(b, &d); err != nil {
			return config.Device{}, err
		}
		d.Added = time.Now().UTC()
		group := state.Group()
		group.Devices = append(slices.DeleteFunc(group.Devices, func(x config.Device) bool { return x.ID == d.ID }), d)
		b, _ = json.Marshal(group)
		welcome, err := crypto.SealTo(state.Identity, d.Pub, b, inv.welcomeContext())
		if err != nil {
			return config.Device{}, err
		}
		if err := errors.Join(conn.Send(ctx, &protocol.Message{Welcome: welcome}), conn.Close()); err != nil {
			return config.Device{}, err
		}
		_, err = state.AddDevices(d)
		return d, err
	}
}

// Join replaces this device's group with that of the device that made link,
// and returns that device's name.
func Join(ctx context.Context, state *config.State, link string) (inviter string, err error) {
	inv, err := parseLink(link)
	if err != nil {
		return "", err
	}
	if bytes.Equal(inv.key, state.Identity.PublicKey().Bytes()) {
		return "", errors.New("this link is for another device to use")
	}
	conn, err := inv.dial(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	me, _ := json.Marshal(config.Device{ID: state.DeviceID(), Name: state.Settings().Name, Pub: state.Identity.PublicKey().Bytes()})
	if err := conn.Send(ctx, &protocol.Message{Join: crypto.Seal(inv.joinKey(), me, nil)}); err != nil {
		return "", err
	}
	for {
		m, err := conn.Recv(ctx)
		if err != nil {
			return "", fmt.Errorf("no answer from %s: %w", inv.name, err)
		}
		if m.Welcome == nil {
			continue
		}
		sender, b, err := crypto.OpenFrom(state.Identity, m.Welcome, inv.welcomeContext())
		if err != nil || !bytes.Equal(sender, inv.key) {
			continue // not from the inviter
		}
		var group config.Group
		if err := json.Unmarshal(b, &group); err != nil {
			return "", err
		}
		if err := state.Set("relay", inv.relay); err != nil {
			return "", err
		}
		return inv.name, state.JoinGroup(group)
	}
}
