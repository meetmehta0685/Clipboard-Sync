// Package lan connects devices on the same network directly. They find each
// other over mDNS and talk over TCP, secured with Noise under the devices'
// identity keys.
package lan

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/grandcat/zeroconf"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

const service = "_clipsync._tcp"

// Options configures the transport.
type Options struct {
	DeviceID string
	Identity *ecdh.PrivateKey
	// Room is mixed into every handshake, so only devices that hold the
	// current group key can connect.
	Room string
	// PeerKey returns the public key of a member of the group, or nil.
	PeerKey func(id string) []byte
	Port    uint16 // 0 picks a free one
	Log     *slog.Logger
}

// Transport is the LAN transport.
type Transport struct {
	Options

	mu      sync.Mutex
	addrs   map[string][]string // discovered host:ports, by device ID
	dialing map[string]bool     // or connected as the dialer, by device ID
	peers   map[string]*peer    // connected, by device ID
}

type peer struct {
	conn  *secureConn
	queue *transport.Queue
}

// New creates a LAN transport.
func New(o Options) *Transport {
	return &Transport{Options: o, addrs: map[string][]string{}, dialing: map[string]bool{}, peers: map[string]*peer{}}
}

func (t *Transport) Name() string { return "lan" }

func (t *Transport) Connected() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.peers) > 0
}

func (t *Transport) Send(m *protocol.Message) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.peers {
		p.queue.Push(m)
	}
}

// Run listens, advertises itself, and connects to the peers it discovers.
func (t *Transport) Run(ctx context.Context, inbox chan<- transport.Incoming) error {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", t.Port))
	if err != nil {
		return err
	}
	go func() {
		for ctx.Err() == nil {
			// Start over now and then: mDNS announces the addresses we had at
			// the start, and reports each peer only once.
			round, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err := t.discover(round, ln.Addr().(*net.TCPAddr).Port); err != nil {
				t.Log.Warn("LAN discovery failed", "err", err)
			}
			<-round.Done()
			cancel()
		}
	}()
	return t.serve(ctx, ln, inbox)
}

func (t *Transport) serve(ctx context.Context, ln net.Listener, inbox chan<- transport.Incoming) error {
	defer context.AfterFunc(ctx, func() { ln.Close() })()
	go t.dialLoop(ctx, inbox)
	for {
		raw, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer raw.Close()
			conn, err := t.accept(raw)
			if err != nil {
				t.Log.Debug("LAN connection rejected", "addr", raw.RemoteAddr(), "err", err)
				return
			}
			t.talk(ctx, conn, inbox)
		}()
	}
}

func (t *Transport) accept(raw net.Conn) (*secureConn, error) {
	return handshake(raw, t.Identity, t.DeviceID, t.Room, nil, func(id string, key []byte) bool {
		return id != t.DeviceID && bytes.Equal(key, t.PeerKey(id))
	})
}

// discover advertises this device and looks for others until ctx ends.
func (t *Transport) discover(ctx context.Context, port int) error {
	srv, err := zeroconf.Register("clipsync-"+t.DeviceID, service, "local.", port, []string{"id=" + t.DeviceID}, nil)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, srv.Shutdown)
	resolver, err := zeroconf.NewResolver()
	if err != nil {
		return err
	}
	found := make(chan *zeroconf.ServiceEntry)
	go func() {
		for e := range found {
			t.discovered(e)
		}
	}()
	return resolver.Browse(ctx, service, "local.", found)
}

func (t *Transport) discovered(e *zeroconf.ServiceEntry) {
	var id string
	for _, txt := range e.Text {
		if v, ok := strings.CutPrefix(txt, "id="); ok {
			id = v
		}
	}
	// Some may belong to virtual networks that we can't reach.
	var addrs []string
	for _, ip := range append(e.AddrIPv4, e.AddrIPv6...) {
		addrs = append(addrs, net.JoinHostPort(ip.String(), fmt.Sprint(e.Port)))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.addrs[id] = addrs
}

// dialLoop connects to discovered peers. Of any two devices only the one with
// the lower ID dials, so they never end up with two connections.
func (t *Transport) dialLoop(ctx context.Context, inbox chan<- transport.Incoming) {
	for ctx.Err() == nil {
		t.mu.Lock()
		for id, addrs := range t.addrs {
			if t.DeviceID < id && !t.dialing[id] {
				t.dialing[id] = true
				go t.dial(ctx, id, addrs, inbox)
			}
		}
		t.mu.Unlock()
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// dial tries a peer's addresses in turn and stays connected to the first that
// works.
func (t *Transport) dial(ctx context.Context, id string, addrs []string, inbox chan<- transport.Incoming) {
	defer func() {
		t.mu.Lock()
		delete(t.dialing, id)
		t.mu.Unlock()
	}()
	key := t.PeerKey(id)
	if key == nil {
		return // it left the group, or we haven't heard of it yet
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	for _, addr := range addrs {
		raw, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Log.Debug("LAN dial failed", "addr", addr, "err", err)
			continue
		}
		defer raw.Close()
		conn, err := handshake(raw, t.Identity, t.DeviceID, t.Room, key, func(got string, _ []byte) bool { return got == id })
		if err != nil {
			t.Log.Debug("LAN handshake failed", "addr", addr, "err", err)
			continue
		}
		t.talk(ctx, conn, inbox)
		return
	}
}

// talk exchanges messages with a peer until the connection fails.
func (t *Transport) talk(ctx context.Context, conn *secureConn, inbox chan<- transport.Incoming) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(ctx, func() { conn.Close() })

	p := &peer{conn, transport.NewQueue()}
	t.mu.Lock()
	if old := t.peers[conn.peerID]; old != nil {
		old.conn.Close() // the peer reconnected before we noticed it was gone
	}
	t.peers[conn.peerID] = p
	t.mu.Unlock()
	t.Log.Info("LAN peer connected", "device", conn.peerID, "addr", conn.RemoteAddr())
	defer func() {
		t.mu.Lock()
		if t.peers[conn.peerID] == p {
			delete(t.peers, conn.peerID)
		}
		t.mu.Unlock()
		t.Log.Info("LAN peer disconnected", "device", conn.peerID)
	}()

	go func() {
		defer cancel()
		for m := p.queue.Next(ctx); m != nil; m = p.queue.Next(ctx) {
			if conn.writeFrame(protocol.Encode(m)) != nil {
				return
			}
		}
	}()
	for {
		b, err := conn.readFrame()
		if err != nil {
			return
		}
		m, err := protocol.Decode(b)
		if err != nil {
			return
		}
		select {
		case inbox <- transport.Incoming{Msg: m, Via: t.Name(), Reply: p.queue.Push}:
		case <-ctx.Done():
			return
		}
	}
}
