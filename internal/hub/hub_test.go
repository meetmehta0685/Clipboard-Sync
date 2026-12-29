package hub

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport/relay"
)

const (
	roomA = "0123456789abcdef0123456789abcdef"
	roomB = "f123456789abcdef0123456789abcdef"
)

func serve(t *testing.T, limits Limits) (*Hub, string) {
	h := New(limits, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return h, srv.URL
}

var roomy = Limits{RoomMessages: 50, RoomBytes: 1 << 20, TotalBytes: 1 << 20}

type conn struct {
	*relay.Conn
	t *testing.T
}

// dial joins a room and returns what was replayed, up to and including Ready.
func dial(t *testing.T, url string, hello protocol.Hello) (conn, []*protocol.Message) {
	t.Helper()
	c, err := relay.Dial(t.Context(), url, &hello)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	conn := conn{c, t}
	var replay []*protocol.Message
	for {
		m := conn.recv()
		replay = append(replay, m)
		if m.Ready {
			return conn, replay
		}
	}
}

func (c conn) recv() *protocol.Message {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 5*time.Second)
	defer cancel()
	m, err := c.Recv(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	return m
}

func (c conn) send(m *protocol.Message) {
	c.t.Helper()
	if err := c.Send(c.t.Context(), m); err != nil {
		c.t.Fatal(err)
	}
}

// clip is a message for a clip with the given number of chunks.
func clip(id string, chunks int64) *protocol.Message {
	return &protocol.Message{Clip: &protocol.Clip{ID: id, Size: chunks * protocol.ChunkSize, Payload: []byte("sealed")}}
}

func chunk(id string, index int) *protocol.Message {
	return &protocol.Message{Chunk: &protocol.Chunk{ID: id, Index: index, Payload: []byte{byte(index)}}}
}

// clips lists the IDs of the clips in a replay.
func clips(replay []*protocol.Message) (ids []string) {
	for _, m := range replay {
		if m.Clip != nil {
			ids = append(ids, m.Clip.ID)
		}
	}
	return ids
}

func TestForwardAckAndReplay(t *testing.T) {
	_, url := serve(t, roomy)
	a, replay := dial(t, url, protocol.Hello{Room: roomA})
	if len(replay) != 1 || replay[0].Gen == "" {
		t.Fatalf("a new room replayed %+v", replay)
	}
	gen := replay[0].Gen
	b, _ := dial(t, url, protocol.Hello{Room: roomA})
	stranger, _ := dial(t, url, protocol.Hello{Room: roomB})

	a.send(clip("one", 1))
	if m := b.recv(); m.Clip == nil || m.Clip.ID != "one" || m.Seq != 1 || m.Gen != gen {
		t.Fatalf("live: %+v", m)
	}
	if m := a.recv(); m.Ack != "one" || m.Seq != 1 || m.Gen != gen {
		t.Fatalf("ack: %+v", m)
	}
	a.send(&protocol.Message{Roster: []byte("sealed")})
	if m := b.recv(); m.Roster == nil || m.Seq != 2 {
		t.Fatalf("live: %+v", m)
	}
	if m := a.recv(); m.Ack != protocol.RosterAck || m.Seq != 2 {
		t.Fatalf("ack: %+v", m)
	}
	a.send(clip("two", 1))
	b.recv()

	_, replay = dial(t, url, protocol.Hello{Room: roomA, Gen: gen, Since: 2})
	if got := clips(replay); !slices.Equal(got, []string{"two"}) {
		t.Errorf("resumed with %v", got)
	}
	_, replay = dial(t, url, protocol.Hello{Room: roomA})
	if got := clips(replay); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("started with %v", got)
	}
	// A cursor from before the relay restarted means nothing now.
	_, replay = dial(t, url, protocol.Hello{Room: roomA, Gen: "other", Since: 99})
	if got := clips(replay); len(got) != 2 {
		t.Errorf("after a restart: %v", got)
	}

	stranger.send(clip("elsewhere", 1))
	if m := stranger.recv(); m.Ack != "elsewhere" || m.Seq != 1 {
		t.Errorf("rooms are mixed up: %+v", m)
	}
}

func TestChunks(t *testing.T) {
	_, url := serve(t, roomy)
	a, _ := dial(t, url, protocol.Hello{Room: roomA})
	b, _ := dial(t, url, protocol.Hello{Room: roomA})
	needs := func(want ...int) {
		t.Helper()
		if m := a.recv(); m.Need == nil || !slices.Equal(m.Need.Indexes, want) {
			t.Fatalf("got %+v, want a need for %v", m, want)
		}
	}
	a.send(clip("one", 3))
	needs(1, 2)
	a.send(chunk("one", 1))
	a.send(chunk("one", 3)) // there is no such chunk
	// The connection broke, so a starts over.
	a.send(clip("one", 3))
	needs(2)
	// b gets each chunk as it comes, and what it asks for again if we have it.
	if m := b.recv(); m.Clip == nil {
		t.Fatalf("got %+v", m)
	}
	if m := b.recv(); m.Chunk == nil || m.Chunk.Index != 1 {
		t.Fatalf("got %+v", m)
	}
	b.send(&protocol.Message{Need: &protocol.Need{ID: "one", Indexes: []int{-1, 0, 1, 2, 3}}})
	if m := b.recv(); m.Chunk == nil || m.Chunk.Index != 1 {
		t.Fatalf("got %+v", m)
	}
	a.send(chunk("one", 2))
	if m := b.recv(); m.Chunk == nil || m.Chunk.Index != 2 {
		t.Fatalf("got %+v", m)
	}
	if m := a.recv(); m.Ack != "one" || m.Seq != 1 {
		t.Fatalf("ack: %+v", m)
	}
	// The acknowledgement got lost.
	a.send(clip("one", 3))
	if m := a.recv(); m.Ack != "one" {
		t.Fatalf("ack: %+v", m)
	}
	// We know nothing of this one, but someone else may.
	b.send(&protocol.Message{Need: &protocol.Need{ID: "gone", Indexes: []int{1}}})
	if m := a.recv(); m.Need == nil || m.Need.ID != "gone" {
		t.Fatalf("got %+v", m)
	}
}

func TestTextOvertakesChunksAndSlowClientsAreDropped(t *testing.T) {
	dropped := false
	c := &client{queue: transport.NewQueue(), limit: 3, drop: func() { dropped = true }}
	for _, m := range []*protocol.Message{chunk("a", 1), chunk("a", 2), clip("b", 1)} {
		c.deliver(m)
	}
	if m := c.queue.Next(t.Context()); m.Clip == nil || dropped {
		t.Fatalf("got %+v first, dropped: %v", m, dropped)
	}
	c.deliver(chunk("a", 1)) // already waiting
	c.deliver(chunk("a", 3))
	if dropped {
		t.Fatal("dropped too early")
	}
	c.deliver(chunk("a", 4))
	if !dropped {
		t.Fatal("not dropped")
	}
}

func TestLimits(t *testing.T) {
	h, url := serve(t, Limits{RoomMessages: 3, RoomBytes: 4000, TotalBytes: 6000})
	check := func() {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		total := 0
		for _, rm := range h.rooms {
			held := 0
			for _, m := range rm.stored {
				n := size(m.Message)
				for _, c := range m.chunks {
					if c != nil {
						n += size(c)
					}
				}
				if n != m.bytes {
					t.Fatalf("a message of %d bytes counts as %d", n, m.bytes)
				}
				held += n
			}
			if held != rm.bytes || rm.bytes > 4000 || len(rm.stored) > 3 {
				t.Fatalf("room holds %d messages, %d bytes, counted as %d", len(rm.stored), held, rm.bytes)
			}
			total += held
		}
		if total != h.bytes || total > 6000 {
			t.Fatalf("hub holds %d bytes, counted as %d", total, h.bytes)
		}
	}
	a, _ := dial(t, url, protocol.Hello{Room: roomA})
	b, _ := dial(t, url, protocol.Hello{Room: roomB})
	a.send(&protocol.Message{Clip: &protocol.Clip{ID: "endless", Size: 1 << 60}}) // ignored
	big := &protocol.Message{Chunk: &protocol.Chunk{Index: 1, Payload: make([]byte, 900)}}
	for i := range 20 {
		for _, c := range []conn{a, b} {
			big.Chunk.ID = fmt.Sprint("clip", i)
			c.send(clip(big.Chunk.ID, 2))
			c.send(big)
			c.send(clip(big.Chunk.ID+"+", 1))
			for c.recv().Ack != big.Chunk.ID+"+" {
			}
			check()
		}
	}
}

func TestRejectsBadHello(t *testing.T) {
	_, url := serve(t, roomy)
	for _, name := range []string{"", "short", roomA + "0", "../" + roomA[3:]} {
		c, err := relay.Dial(t.Context(), url, &protocol.Hello{Room: name})
		if err != nil {
			t.Fatal(err)
		}
		if m, err := c.Recv(t.Context()); err == nil {
			t.Errorf("joined room %q: %+v", name, m)
		}
	}
}

func TestEmptyRoomsAreForgotten(t *testing.T) {
	h, url := serve(t, roomy)
	rooms := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.rooms)
	}
	a, _ := dial(t, url, protocol.Hello{Room: roomA})
	b, _ := dial(t, url, protocol.Hello{Room: roomB})
	b.send(clip("kept", 1))
	b.recv()
	a.Close()
	b.Close()
	for deadline := time.Now().Add(5 * time.Second); rooms() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d rooms left", rooms())
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, rm := range h.rooms {
		rm.emptied = time.Now().Add(-roomLifetime - time.Hour)
	}
	h.sweep()
	if len(h.rooms) != 0 || h.bytes != 0 {
		t.Fatalf("%d rooms, %d bytes left", len(h.rooms), h.bytes)
	}
}
