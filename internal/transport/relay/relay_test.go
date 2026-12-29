package relay

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
	"github.com/meetmehta0685/Clipboard-Sync/internal/transport"
)

func TestReconnectsFromTheLatestCursor(t *testing.T) {
	accepted := make(chan *Conn)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- NewConn(ws)
	}))
	defer srv.Close()

	var seq uint64
	hello := func() *protocol.Hello { seq++; return &protocol.Hello{Since: seq} }
	tr := New(srv.URL, hello, slog.New(slog.DiscardHandler))
	inbox := make(chan transport.Incoming)
	go tr.Run(t.Context(), inbox)
	for want := uint64(1); want <= 2; want++ {
		conn := <-accepted
		if m, err := conn.Recv(t.Context()); err != nil || m.Hello == nil || m.Hello.Since != want {
			t.Fatalf("connection %d: got %+v, %v", want, m, err)
		}
		if tr.Connected() {
			t.Error("connected before the replay ended")
		}
		if err := conn.Send(t.Context(), &protocol.Message{Ready: true}); err != nil {
			t.Fatal(err)
		}
		if in := <-inbox; !in.Msg.Ready || !tr.Connected() {
			t.Fatalf("got %+v, connected: %v", in.Msg, tr.Connected())
		}
		tr.Send(&protocol.Message{Ack: "x"})
		if m, err := conn.Recv(t.Context()); err != nil || m.Ack != "x" {
			t.Fatalf("got %+v, %v", m, err)
		}
		conn.ws.CloseNow()
		for deadline := time.Now().Add(5 * time.Second); tr.Connected(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("didn't notice the connection broke")
			}
		}
	}
}
