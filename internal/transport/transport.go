// Package transport defines the paths between devices. The engine announces
// every clip on all of them and ignores duplicates. Replies go back the way the
// message came.
package transport

import (
	"context"
	"slices"
	"sync"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Incoming is a received message.
type Incoming struct {
	Msg   *protocol.Message
	Via   string                  // name of the transport
	Reply func(*protocol.Message) // sends back the way it came, like Send
}

// Transport is one path to other devices.
type Transport interface {
	Name() string
	// Run keeps the transport connected, delivering what it receives to
	// inbox, until ctx ends.
	Run(ctx context.Context, inbox chan<- Incoming) error
	// Send queues a message for every peer connected right now. It never
	// blocks.
	Send(*protocol.Message)
	// Connected reports whether there is any such peer.
	Connected() bool
}

// Queue holds one connection's outgoing messages. Everything goes ahead of
// chunks, so a line of text never waits behind a large image.
type Queue struct {
	mu     sync.Mutex
	urgent []*protocol.Message
	chunks []*protocol.Message
	wake   chan struct{}
}

// NewQueue returns an empty queue.
func NewQueue() *Queue { return &Queue{wake: make(chan struct{}, 1)} }

// Push adds a message. A chunk that is already waiting isn't added again, so
// impatient peers can't pile up duplicates on a slow connection.
func (q *Queue) Push(m *protocol.Message) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c := m.Chunk; c == nil {
		q.urgent = append(q.urgent, m)
	} else if !slices.ContainsFunc(q.chunks, func(m *protocol.Message) bool {
		return m.Chunk.ID == c.ID && m.Chunk.Index == c.Index
	}) {
		q.chunks = append(q.chunks, m)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Len returns the number of waiting messages.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.urgent) + len(q.chunks)
}

// Next waits for the next message. It returns nil once ctx ends.
func (q *Queue) Next(ctx context.Context) *protocol.Message {
	for {
		if m := q.pop(); m != nil {
			return m
		}
		select {
		case <-q.wake:
		case <-ctx.Done():
			return nil
		}
	}
}

func (q *Queue) pop() (m *protocol.Message) {
	q.mu.Lock()
	defer q.mu.Unlock()
	lane := &q.urgent
	if len(*lane) == 0 {
		lane = &q.chunks
	}
	if len(*lane) > 0 {
		m, (*lane)[0] = (*lane)[0], nil // let it be collected
		*lane = (*lane)[1:]
	}
	return m
}
