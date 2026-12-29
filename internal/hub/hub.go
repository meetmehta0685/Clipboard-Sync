// Package hub is the relay server. Devices that know a room's name join it
// over a WebSocket and exchange encrypted messages. The hub keeps recent ones
// in memory for devices that were away.
package hub

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport/relay"
)

// Anyone can create rooms, so both their number and what they store in total
// are bounded.
const (
	maxRooms     = 10_000
	roomLifetime = 7 * 24 * time.Hour // of a room nobody is in
	// maxBehind is how many messages a client may fall behind.
	maxBehind = 512
)

// limits bounds what the hub stores.
type limits struct{ roomMessages, roomBytes, totalBytes int }

// Hub is the relay server.
type Hub struct {
	limits limits

	mu    sync.Mutex
	rooms map[string]*room
	bytes int // stored in all rooms
}

// New creates a hub.
func New() *Hub {
	return &Hub{limits: limits{50, 64 << 20, 512 << 20}, rooms: map[string]*room{}}
}

type room struct {
	gen     string // identifies this incarnation of the room
	seq     uint64 // of the newest message
	stored  []*message
	bytes   int
	clients map[*client]struct{}
	emptied time.Time
}

// message is a stored message, with its chunks if it is a clip.
type message struct {
	*protocol.Message
	chunks []*protocol.Message // by index, nil where missing; the clip itself has chunk 0
	bytes  int
}

func (m *message) missing() (indexes []int) {
	for i, chunk := range m.chunks {
		if i > 0 && chunk == nil {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

type client struct {
	queue *transport.Queue
	limit int // of the queue
	drop  context.CancelFunc
}

// deliver queues a message. A client that can't keep up is dropped; it catches
// up when it reconnects.
func (c *client) deliver(m *protocol.Message) {
	c.queue.Push(m)
	if c.queue.Len() > c.limit {
		c.drop()
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	_ = h.serve(r.Context(), ws) // clients come and go
}

var roomName = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (h *Hub) serve(ctx context.Context, ws *websocket.Conn) error {
	conn := relay.NewConn(ws)
	helloCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	m, err := conn.Recv(helloCtx)
	if err != nil {
		return err
	}
	if m.Hello == nil || !roomName.MatchString(m.Hello.Room) {
		return ws.Close(websocket.StatusPolicyViolation, "expected hello")
	}

	ctx, drop := context.WithCancel(ctx)
	defer drop()
	c := &client{queue: transport.NewQueue(), drop: drop}
	rm, err := h.join(m.Hello, c)
	if err != nil {
		return ws.Close(websocket.StatusTryAgainLater, err.Error())
	}
	defer h.leave(m.Hello.Room, rm, c)
	return conn.Serve(ctx, c.queue, func(m *protocol.Message) { h.handle(rm, c, m) })
}

// join adds c to a room, creating it if needed, and queues what c missed.
func (h *Hub) join(hello *protocol.Hello, c *client) (*room, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rm := h.rooms[hello.Room]
	if rm == nil {
		h.sweep()
		if len(h.rooms) >= maxRooms {
			return nil, errors.New("relay is full")
		}
		rm = &room{gen: rand.Text(), clients: map[*client]struct{}{}}
		h.rooms[hello.Room] = rm
	}
	rm.clients[c] = struct{}{}

	for _, m := range rm.stored {
		if hello.Gen != rm.gen || m.Seq > hello.Since {
			c.queue.Push(m.Message)
		}
	}
	c.queue.Push(&protocol.Message{Ready: true, Gen: rm.gen, Seq: rm.seq})
	c.limit = c.queue.Len() + maxBehind
	return rm, nil
}

func (h *Hub) leave(name string, rm *room, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(rm.clients, c)
	rm.emptied = time.Now()
	if len(rm.clients) == 0 && len(rm.stored) == 0 {
		delete(h.rooms, name)
	}
}

// sweep forgets the rooms that have been empty for too long.
func (h *Hub) sweep() {
	for name, rm := range h.rooms {
		if len(rm.clients) == 0 && time.Since(rm.emptied) > roomLifetime {
			h.bytes -= rm.bytes
			delete(h.rooms, name)
		}
	}
}

func (h *Hub) handle(rm *room, from *client, m *protocol.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// What gets stored must have nothing in it that size doesn't count.
	switch {
	case m.Clip != nil, m.Roster != nil, m.Rekey != nil:
		h.accept(rm, from, &protocol.Message{Clip: m.Clip, Roster: m.Roster, Rekey: m.Rekey})
	case m.Chunk != nil:
		h.acceptChunk(rm, from, &protocol.Message{Chunk: m.Chunk})
	case m.Need != nil:
		if msg := rm.find(m.Need.ID); msg == nil {
			rm.broadcast(from, m) // the clip's sender may have it
		} else {
			for _, i := range m.Need.Indexes {
				if i > 0 && i < len(msg.chunks) && msg.chunks[i] != nil {
					from.deliver(msg.chunks[i])
				} // else it is on its way: we ask the sender ourselves
			}
		}
	case m.Join != nil, m.Welcome != nil:
		rm.broadcast(from, m) // pairing needs both devices present anyway
	}
}

// accept numbers a message, stores it and forwards it. A clip that is already
// stored was resent because the sender doesn't know whether we got all of it.
func (h *Hub) accept(rm *room, from *client, m *protocol.Message) {
	msg := &message{Message: m}
	if m.Clip != nil {
		if m.Clip.Size <= 0 || m.Clip.Size > protocol.MaxClipSize {
			return
		}
		if old := rm.find(m.Clip.ID); old != nil {
			if old.missing() != nil {
				// Some may have given up on it. It isn't numbered, so that
				// it doesn't set their cursors back.
				rm.broadcast(from, &protocol.Message{Clip: old.Clip})
			}
			rm.answer(from, old)
			return
		}
		msg.chunks = make([]*protocol.Message, m.Clip.Chunks())
	}
	rm.seq++
	m.Seq, m.Gen = rm.seq, rm.gen
	rm.stored = append(rm.stored, msg)
	h.store(rm, msg, m)
	rm.broadcast(from, m)
	rm.answer(from, msg)
}

// acceptChunk stores a chunk and forwards it, unless everyone already got it.
func (h *Hub) acceptChunk(rm *room, from *client, m *protocol.Message) {
	if msg := rm.find(m.Chunk.ID); msg != nil {
		i := m.Chunk.Index
		if i < 1 || i >= len(msg.chunks) || msg.chunks[i] != nil {
			return
		}
		msg.chunks[i] = m
		h.store(rm, msg, m)
		if msg.missing() == nil {
			rm.answer(from, msg)
		}
	}
	rm.broadcast(from, m)
}

// answer tells a message's sender that we have it, or what is missing.
func (rm *room) answer(to *client, m *message) {
	reply := &protocol.Message{Seq: rm.seq, Gen: rm.gen} // it was sent everything until now
	if m.Roster != nil {
		reply.Ack = protocol.RosterAck
	} else if m.Clip != nil {
		if missing := m.missing(); missing != nil {
			to.deliver(&protocol.Message{Need: &protocol.Need{ID: m.Clip.ID, Indexes: missing}})
			return
		}
		reply.Ack = m.Clip.ID
	}
	to.deliver(reply)
}

// store accounts for m, which is now part of msg, then drops the room's oldest
// messages, possibly msg itself, until it is within the limits.
func (h *Hub) store(rm *room, msg *message, m *protocol.Message) {
	n := size(m)
	msg.bytes += n
	rm.bytes += n
	h.bytes += n
	for len(rm.stored) > 0 && (len(rm.stored) > h.limits.roomMessages || rm.bytes > h.limits.roomBytes || h.bytes > h.limits.totalBytes) {
		oldest := rm.stored[0]
		rm.stored = slices.Delete(rm.stored, 0, 1)
		rm.bytes -= oldest.bytes
		h.bytes -= oldest.bytes
	}
}

// size is roughly how much memory a stored message takes.
func size(m *protocol.Message) int {
	n := 512 + len(m.Roster) + len(m.Rekey)
	if c := m.Clip; c != nil {
		n += len(c.ID) + len(c.Origin) + len(c.Type) + len(c.Payload)
	}
	if c := m.Chunk; c != nil {
		n += len(c.ID) + len(c.Payload)
	}
	return n
}

// find returns the stored clip with the given ID, or nil.
func (rm *room) find(id string) *message {
	i := slices.IndexFunc(rm.stored, func(m *message) bool { return m.Clip != nil && m.Clip.ID == id })
	if i < 0 {
		return nil
	}
	return rm.stored[i]
}

func (rm *room) broadcast(from *client, m *protocol.Message) {
	for c := range rm.clients {
		if c != from {
			c.deliver(m)
		}
	}
}
