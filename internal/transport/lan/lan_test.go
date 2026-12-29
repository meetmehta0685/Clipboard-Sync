package lan

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/crypto"
	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

type device struct {
	*Transport
	addr  string
	inbox chan transport.Incoming
}

type identities map[string]*ecdh.PrivateKey

// start serves a device on localhost. trusted is its device list.
func start(t *testing.T, id, room string, trusted identities) device {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := device{addr: ln.Addr().String(), inbox: make(chan transport.Incoming, 16)}
	d.Transport = New(Options{DeviceID: id, Identity: trusted[id], Room: room, Log: slog.New(slog.DiscardHandler), PeerKey: func(id string) []byte {
		if k := trusted[id]; k != nil {
			return k.PublicKey().Bytes()
		}
		return nil
	}})
	go d.serve(t.Context(), ln, d.inbox)
	return d
}

// discover tells d about other, as mDNS would.
func (d device) discover(other device) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addrs[other.DeviceID] = []string{"127.0.0.1:1", other.addr} // nothing listens on the first
}

func (d device) waitConnected(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !d.Connected(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not connected")
		}
	}
}

func TestExchange(t *testing.T) {
	ids := identities{"a": crypto.NewIdentity(), "b": crypto.NewIdentity()}
	a, b := start(t, "a", "room", ids), start(t, "b", "room", ids)
	a.discover(b)
	b.discover(a)
	a.waitConnected(t)
	b.waitConnected(t)

	payload := bytes.Repeat([]byte("0123456789"), protocol.ChunkSize/10) // several Noise records
	a.Send(&protocol.Message{Chunk: &protocol.Chunk{ID: "big", Index: 1, Payload: payload}})
	in := <-b.inbox
	if in.Msg.Chunk == nil || !bytes.Equal(in.Msg.Chunk.Payload, payload) || in.Via != "lan" {
		t.Fatal("the chunk got damaged")
	}
	in.Reply(&protocol.Message{Need: &protocol.Need{ID: "big"}})
	if in := <-a.inbox; in.Msg.Need == nil {
		t.Fatalf("got %+v", in.Msg)
	}
	for _, d := range []device{a, b} {
		d.mu.Lock()
		if len(d.peers) != 1 {
			t.Errorf("%s has %d connections", d.DeviceID, len(d.peers))
		}
		d.mu.Unlock()
	}
}

func TestReconnects(t *testing.T) {
	ids := identities{"a": crypto.NewIdentity(), "b": crypto.NewIdentity()}
	a, b := start(t, "a", "room", ids), start(t, "b", "room", ids)
	a.discover(b)
	a.waitConnected(t)
	b.waitConnected(t)
	b.mu.Lock()
	old := b.peers["a"]
	b.mu.Unlock()
	old.conn.Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b.mu.Lock()
		p := b.peers["a"]
		b.mu.Unlock()
		if p != nil && p != old {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("did not reconnect")
		}
	}
}

func TestRejectsOutsiders(t *testing.T) {
	ids := identities{"a": crypto.NewIdentity(), "b": crypto.NewIdentity()}
	b := start(t, "b", "room", ids)
	bKey := ids["b"].PublicKey().Bytes()
	try := func(identity *ecdh.PrivateKey, id, room string) error {
		raw, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		_, err = handshake(raw, identity, id, room, bKey, func(string, []byte) bool { return true })
		return err
	}
	if err := try(ids["a"], "a", "room"); err != nil {
		t.Fatal("rejected a member:", err)
	}
	if try(crypto.NewIdentity(), "a", "room") == nil {
		t.Error("accepted a stranger that says it is a")
	}
	if try(crypto.NewIdentity(), "c", "room") == nil {
		t.Error("accepted an unknown device")
	}
	if try(ids["a"], "a", "old room") == nil {
		t.Error("accepted a device with an old group key")
	}
	if try(ids["b"], "b", "room") == nil {
		t.Error("connected to itself")
	}
}

func TestServeStops(t *testing.T) {
	ids := identities{"a": crypto.NewIdentity()}
	tr := New(Options{DeviceID: "a", Identity: ids["a"], Log: slog.New(slog.DiscardHandler)})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- tr.serve(ctx, ln, nil) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still serving")
	}
}
