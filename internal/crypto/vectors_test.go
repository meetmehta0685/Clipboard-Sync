package crypto

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

// vectors is also read by web/test/*.test.ts, which prove that the phone
// app derives the same keys and understands the same messages.
type vectors struct {
	GroupKey  GroupKey          `json:"group_key"`
	Room      string            `json:"room"`
	Clip      *protocol.Message `json:"clip"`
	Chunk     *protocol.Message `json:"chunk"` // index 1 of the same clip
	Roster    *protocol.Message `json:"roster"`
	Recipient []byte            `json:"recipient"` // private key
	Sender    []byte            `json:"sender"`    // public key
	Rekey     *protocol.Message `json:"rekey"`     // a config.Group sealed to recipient
	Derived   []byte            `json:"derived"`   // from the group key for the purpose "test"
}

const (
	rekeyContext = "clipsync rekey"
	groupJSON    = `{"key":"%s","epoch":2,"devices":[]}`
)

func makeVectors() vectors {
	key, sender, recipient := NewGroupKey(), NewIdentity(), NewIdentity()
	clip := &protocol.Clip{ID: "CLIP", Origin: "DEVICE", Clock: 42, Type: protocol.Text, Size: protocol.ChunkSize + 1, Sent: 1700000000000}
	clip.Payload = key.SealChunk(clip, 0, []byte("chunk 0 ✓"))
	box, err := SealTo(sender, recipient.PublicKey().Bytes(), fmt.Appendf(nil, groupJSON, base64.StdEncoding.EncodeToString(NewGroupKey())), rekeyContext)
	if err != nil {
		panic(err)
	}
	return vectors{
		GroupKey:  key,
		Room:      key.Room(),
		Clip:      &protocol.Message{Clip: clip},
		Chunk:     &protocol.Message{Chunk: &protocol.Chunk{ID: clip.ID, Index: 1, Payload: key.SealChunk(clip, 1, []byte("chunk 1"))}},
		Roster:    &protocol.Message{Roster: key.SealRoster([]byte("roster"))},
		Recipient: recipient.Bytes(),
		Sender:    sender.PublicKey().Bytes(),
		Rekey:     &protocol.Message{Rekey: box},
		Derived:   Derive(key, "test", 16),
	}
}

func TestVectors(t *testing.T) {
	const path = "testdata/vectors.json"
	if *update {
		b, _ := json.MarshalIndent(makeVectors(), "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	check := func(what string, got []byte, err error, want string) {
		t.Helper()
		if err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", what, got, err)
		}
	}
	check("room", []byte(v.GroupKey.Room()), nil, v.Room)
	check("derived", Derive(v.GroupKey, "test", 16), nil, string(v.Derived))
	got, err := v.GroupKey.OpenChunk(v.Clip.Clip, 0, v.Clip.Clip.Payload)
	check("clip", got, err, "chunk 0 ✓")
	got, err = v.GroupKey.OpenChunk(v.Clip.Clip, 1, v.Chunk.Chunk.Payload)
	check("chunk", got, err, "chunk 1")
	got, err = v.GroupKey.OpenRoster(v.Roster.Roster)
	check("roster", got, err, "roster")
	me, err := ecdh.X25519().NewPrivateKey(v.Recipient)
	if err != nil {
		t.Fatal(err)
	}
	sender, got, err := OpenFrom(me, v.Rekey.Rekey, rekeyContext)
	if err != nil || !bytes.Contains(got, []byte(`"epoch":2`)) {
		t.Errorf("rekey: got %q, %v", got, err)
	}
	if !bytes.Equal(sender, v.Sender) {
		t.Error("rekey: wrong sender")
	}
}
