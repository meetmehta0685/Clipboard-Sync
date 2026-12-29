// Package hub is the relay server. Devices that know a room's name join it
// over a WebSocket and exchange encrypted messages. The hub keeps recent ones
// in memory for devices that were away.
package hub

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Anyone can create rooms, so both their number and what they store in total
// are bounded.
const (
	maxRooms     = 10_000
	roomLifetime = 7 * 24 * time.Hour // of a room nobody is in
	writeTimeout = 30 * time.Second
	pingInterval = 30 * time.Second
	// sendBuffer is how many frames a client may fall behind.
	sendBuffer = 512
)

// Limits bounds what the hub stores.
type Limits struct {
	RoomMessages int
	RoomBytes    int
	TotalBytes   int
}

// Hub is the relay server.
type Hub struct {
	limits Limits
	log    *slog.Logger

	mu    sync.Mutex
	rooms map[string]*room
	bytes int // stored in all rooms
}

// New creates a hub.
func New(limits Limits, log *slog.Logger) *Hub {
	return &Hub{limits: limits, log: log, rooms: map[string]*room{}}
}

type room struct {
	gen     string // identifies this incarnation of the room
	seq     uint64 // of the newest message
	stored  []*message
	bytes   int
	clients map[*client]struct{}
	emptied time.Time
}

// message is a stored message, with the chunks that followed it if it is a
// clip.
type message struct {
	seq    uint64
	clipID string
	frame  []byte
	total  int            // number of chunks, including the one in frame
	chunks map[int][]byte // the others that arrived
	bytes  int
}

func (m *message) complete() bool { return len(m.chunks) >= m.total-1 }

type client struct {
	send chan []byte
	drop context.CancelFunc
}

// deliver queues a frame. A client that can't keep up is dropped rather than
// stalling the room; it catches up when it reconnects.
func (c *client) deliver(frame []byte) {
	select {
	case c.send <- frame:
	default:
		c.drop()
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(protocol.MaxFrame)
	err = h.serve(r.Context(), ws)
	h.log.Debug("client disconnected", "err", err)
}

var roomName = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (h *Hub) serve(ctx context.Context, ws *websocket.Conn) error {
	helloCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, frame, err := ws.Read(helloCtx)
	if err != nil {
		return err
	}
	m, err := protocol.Decode(frame)
	if err != nil || m.Hello == nil || !roomName.MatchString(m.Hello.Room) {
		return ws.Close(websocket.StatusPolicyViolation, "expected hello")
	}

	ctx, drop := context.WithCancel(ctx)
	defer drop()
	c := &client{send: make(chan []byte, sendBuffer), drop: drop}
	rm, replay, err := h.join(m.Hello, c)
	if err != nil {
		return ws.Close(websocket.StatusTryAgainLater, err.Error())
	}
	defer h.leave(m.Hello.Room, rm, c)
	go func() {
		defer drop()
		_ = write(ctx, ws, replay, c.send)
	}()

	for {
		_, frame, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		m, err := protocol.Decode(frame)
		if err != nil {
			return ws.Close(websocket.StatusPolicyViolation, "malformed message")
		}
		h.handle(rm, c, m, frame)
	}
}

// write sends the replay, then live messages and pings, until ctx ends.
func write(ctx context.Context, ws *websocket.Conn, replay [][]byte, live <-chan []byte) error {
	send := func(frame []byte) error {
		ctx, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		return ws.Write(ctx, websocket.MessageText, frame)
	}
	for _, frame := range replay {
		if err := send(frame); err != nil {
			return err
		}
	}
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	for {
		select {
		case frame := <-live:
			if err := send(frame); err != nil {
				return err
			}
		case <-ping.C:
			ctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := ws.Ping(ctx)
			cancel()
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// join adds c to a room, creating it if needed, and returns the frames c has
// to catch up on.
func (h *Hub) join(hello *protocol.Hello, c *client) (*room, [][]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rm := h.rooms[hello.Room]
	if rm == nil {
		h.sweep()
		if len(h.rooms) >= maxRooms {
			return nil, nil, errors.New("relay is full")
		}
		rm = &room{gen: rand.Text(), clients: map[*client]struct{}{}}
		h.rooms[hello.Room] = rm
	}
	rm.clients[c] = struct{}{}

	var replay [][]byte
	for _, m := range rm.stored {
		if hello.Gen == rm.gen && m.seq <= hello.Since {
			continue
		}
		replay = append(replay, m.frame)
		for _, chunk := range m.chunks {
			replay = append(replay, chunk)
		}
	}
	ready := protocol.Encode(&protocol.Message{Ready: true, Gen: rm.gen, Seq: rm.seq})
	return rm, append(replay, ready), nil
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

func (h *Hub) handle(rm *room, from *client, m *protocol.Message, frame []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case m.Clip != nil, m.Roster != nil, m.Rekey != nil:
		h.accept(rm, from, m)
	case m.Chunk != nil:
		h.acceptChunk(rm, from, m.Chunk, frame)
	case m.Need != nil:
		// Pass on only what isn't stored, for the clip's sender to answer.
		if missing := rm.answer(from, m.Need); len(missing) > 0 {
			rm.broadcast(from, protocol.Encode(&protocol.Message{Need: &protocol.Need{ID: m.Need.ID, Indexes: missing}}))
		}
	case m.Join != nil, m.Welcome != nil:
		rm.broadcast(from, frame) // pairing needs both devices present anyway
	}
}

// accept numbers a message, stores it and forwards it. A clip that is already
// stored was resent because the sender doesn't know whether we got all of it.
func (h *Hub) accept(rm *room, from *client, m *protocol.Message) {
	msg := &message{chunks: map[int][]byte{}}
	if m.Clip != nil {
		if old := rm.find(m.Clip.ID); old != nil {
			rm.ack(from, old)
			return
		}
		msg.clipID, msg.total = m.Clip.ID, m.Clip.Chunks()
	}
	rm.seq++
	msg.seq = rm.seq
	m.Seq, m.Gen = rm.seq, rm.gen
	msg.frame = protocol.Encode(m)
	rm.stored = append(rm.stored, msg)
	h.store(rm, msg, len(msg.frame))
	rm.broadcast(from, msg.frame)
	rm.ack(from, msg)
}

// acceptChunk stores a chunk and forwards it, unless everyone already got it.
func (h *Hub) acceptChunk(rm *room, from *client, c *protocol.Chunk, frame []byte) {
	msg := rm.find(c.ID)
	if msg != nil {
		if c.Index < 1 || c.Index >= msg.total || msg.chunks[c.Index] != nil {
			return
		}
		msg.chunks[c.Index] = frame
		h.store(rm, msg, len(frame))
		rm.ack(from, msg)
	}
	rm.broadcast(from, frame)
}

// ack tells the sender of a message that it is stored, once all of it is.
func (rm *room) ack(to *client, m *message) {
	if m.complete() {
		to.deliver(protocol.Encode(&protocol.Message{Ack: m.clipID, Seq: m.seq, Gen: rm.gen}))
	}
}

// store accounts for n more bytes in msg, then drops the room's oldest
// messages, possibly msg itself, until it is within the limits.
func (h *Hub) store(rm *room, msg *message, n int) {
	msg.bytes += n
	rm.bytes += n
	h.bytes += n
	for len(rm.stored) > 0 && (len(rm.stored) > h.limits.RoomMessages || rm.bytes > h.limits.RoomBytes || h.bytes > h.limits.TotalBytes) {
		oldest := rm.stored[0]
		rm.stored = slices.Delete(rm.stored, 0, 1)
		rm.bytes -= oldest.bytes
		h.bytes -= oldest.bytes
	}
}

// find returns the stored clip with the given ID.
func (rm *room) find(clipID string) *message {
	if clipID == "" {
		return nil
	}
	i := slices.IndexFunc(rm.stored, func(m *message) bool { return m.clipID == clipID })
	if i < 0 {
		return nil
	}
	return rm.stored[i]
}

func (rm *room) broadcast(from *client, frame []byte) {
	for c := range rm.clients {
		if c != from {
			c.deliver(frame)
		}
	}
}

// answer sends the requested chunks that are stored and returns the others.
func (rm *room) answer(to *client, n *protocol.Need) (missing []int) {
	msg := rm.find(n.ID)
	for _, i := range n.Indexes {
		if msg != nil && msg.chunks[i] != nil {
			to.deliver(msg.chunks[i])
		} else {
			missing = append(missing, i)
		}
	}
	return missing
}
