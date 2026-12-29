package transport

import (
	"context"
	"testing"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

func TestQueue(t *testing.T) {
	q := NewQueue()
	chunk := func(id string, i int) *protocol.Message {
		return &protocol.Message{Chunk: &protocol.Chunk{ID: id, Index: i}}
	}
	first, second, third := chunk("a", 1), chunk("a", 2), chunk("b", 1)
	text, need := &protocol.Message{Clip: &protocol.Clip{}}, &protocol.Message{Need: &protocol.Need{}}
	for _, m := range []*protocol.Message{first, second, text, chunk("a", 1), third, need} {
		q.Push(m)
	}
	ctx, cancel := context.WithCancel(context.Background())
	for i, want := range []*protocol.Message{text, need, first, second, third} {
		if got := q.Next(ctx); got != want {
			t.Fatalf("message %d: got %+v", i, got)
		}
	}
	q.Push(first) // it is no longer waiting, so it may be sent again
	if q.Next(ctx) != first {
		t.Fatal("a resent chunk was dropped")
	}
	cancel()
	if m := q.Next(ctx); m != nil {
		t.Fatalf("got %+v from an empty queue", m)
	}
}
