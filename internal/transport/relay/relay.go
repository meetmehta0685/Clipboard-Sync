// Package relay is the client for the relay server.
package relay

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

// Transport keeps a connection to one relay room.
type Transport struct {
	url   string
	hello func() *protocol.Hello
	log   *slog.Logger
	queue atomic.Pointer[transport.Queue] // nil while disconnected
}

// New creates a transport for the relay at url. hello is called on every
// connection, so it can resume from the latest cursor.
func New(url string, hello func() *protocol.Hello, log *slog.Logger) *Transport {
	return &Transport{url: url, hello: hello, log: log}
}

func (t *Transport) Name() string    { return "relay" }
func (t *Transport) Connected() bool { return t.queue.Load() != nil }

func (t *Transport) Send(m *protocol.Message) {
	if q := t.queue.Load(); q != nil {
		q.Push(m)
	}
}

const (
	minBackoff = 500 * time.Millisecond
	maxBackoff = 30 * time.Second
)

// Run reconnects with jittered exponential backoff until ctx ends.
func (t *Transport) Run(ctx context.Context, inbox chan<- transport.Incoming) error {
	backoff := minBackoff
	for {
		start := time.Now()
		err := t.session(ctx, inbox)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) > maxBackoff {
			backoff = minBackoff
		}
		t.log.Warn("relay disconnected", "url", t.url, "err", err)
		select {
		case <-time.After(backoff/2 + rand.N(backoff/2)):
		case <-ctx.Done():
			return ctx.Err()
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (t *Transport) session(ctx context.Context, inbox chan<- transport.Incoming) error {
	conn, err := Dial(ctx, t.url, t.hello())
	if err != nil {
		return err
	}
	defer conn.ws.CloseNow()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	queue := transport.NewQueue()
	defer t.queue.Store(nil)
	go func() {
		for m := queue.Next(ctx); m != nil; m = queue.Next(ctx) {
			if err := conn.Send(ctx, m); err != nil {
				cancel(err)
				return
			}
		}
	}()
	go func() { cancel(conn.keepAlive(ctx)) }()

	for {
		m, err := conn.Recv(ctx)
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return err
		}
		if m.Ready {
			t.log.Info("relay connected", "url", t.url)
			t.queue.Store(queue)
		}
		select {
		case inbox <- transport.Incoming{Msg: m, Via: t.Name(), Reply: queue.Push}:
		case <-ctx.Done():
		}
	}
}

// Conn is a connection to a relay room.
type Conn struct{ ws *websocket.Conn }

// Dial connects to the relay at url and joins the room in hello.
func Dial(ctx context.Context, url string, hello *protocol.Hello) (*Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, url+"/ws", nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(protocol.MaxFrame)
	c := &Conn{ws}
	if err := c.Send(ctx, &protocol.Message{Hello: hello}); err != nil {
		ws.CloseNow()
		return nil, err
	}
	return c, nil
}

// Send writes a message.
func (c *Conn) Send(ctx context.Context, m *protocol.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.ws.Write(ctx, websocket.MessageText, protocol.Encode(m))
}

// Recv reads a message.
func (c *Conn) Recv(ctx context.Context) (*protocol.Message, error) {
	_, b, err := c.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	return protocol.Decode(b)
}

// Close says goodbye. If it returns nil, the relay has processed everything
// sent before it.
func (c *Conn) Close() error { return c.ws.Close(websocket.StatusNormalClosure, "") }

// keepAlive pings the relay until it stops answering, which is how a laptop
// that slept finds out that its connection is dead.
func (c *Conn) keepAlive(ctx context.Context) error {
	for {
		select {
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
		pong, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := c.ws.Ping(pong)
		cancel()
		if err != nil {
			return err
		}
	}
}
