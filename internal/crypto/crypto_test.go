package crypto

import (
	"testing"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

func TestChunksAreBoundToHeaderAndIndex(t *testing.T) {
	key := NewGroupKey()
	header := protocol.Clip{ID: "id", Origin: "a", Clock: 7, Type: protocol.Text, Size: 5, Sent: 1}
	box := key.SealChunk(&header, 1, []byte("hello"))
	if got, err := key.OpenChunk(&header, 1, box); err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := key.OpenChunk(&header, 2, box); err == nil {
		t.Error("opened at another index")
	}
	if _, err := NewGroupKey().OpenChunk(&header, 1, box); err == nil {
		t.Error("opened with another key")
	}
	for name, change := range map[string]func(*protocol.Clip){
		"id":     func(c *protocol.Clip) { c.ID = "other" },
		"origin": func(c *protocol.Clip) { c.Origin = "b" },
		"clock":  func(c *protocol.Clip) { c.Clock++ },
		"type":   func(c *protocol.Clip) { c.Type = protocol.File },
		"size":   func(c *protocol.Clip) { c.Size++ },
		"sent":   func(c *protocol.Clip) { c.Sent++ },
	} {
		changed := header
		change(&changed)
		if _, err := key.OpenChunk(&changed, 1, box); err == nil {
			t.Errorf("opened with another %s", name)
		}
	}
}

func TestSealTo(t *testing.T) {
	sender, me, other := NewIdentity(), NewIdentity(), NewIdentity()
	box, err := SealTo(sender, me.PublicKey().Bytes(), []byte("secret"), "context")
	if err != nil {
		t.Fatal(err)
	}
	from, got, err := OpenFrom(me, box, "context")
	if err != nil || string(got) != "secret" || string(from) != string(sender.PublicKey().Bytes()) {
		t.Fatalf("got %q from %x, %v", got, from, err)
	}
	if _, _, err := OpenFrom(other, box, "context"); err == nil {
		t.Error("another device opened it")
	}
	if _, _, err := OpenFrom(me, box, "other context"); err == nil {
		t.Error("opened in another context")
	}
	copy(box[KeySize:], other.PublicKey().Bytes())
	if _, _, err := OpenFrom(me, box, "context"); err == nil {
		t.Error("opened with a forged sender")
	}
	for n := range box {
		if _, _, err := OpenFrom(me, box[:n], "context"); err == nil {
			t.Fatalf("opened when cut to %d bytes", n)
		}
	}
}
