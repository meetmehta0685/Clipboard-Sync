// Package protocol defines the messages exchanged with the relay and with LAN
// peers. They are JSON so the phone app can speak the same protocol;
// web/src/protocol.ts mirrors this file.
package protocol

import (
	"encoding/json"
	"fmt"
)

const (
	// ChunkSize is the plaintext size of every chunk but the last. It keeps
	// frames small so text is never stuck behind a large image.
	ChunkSize = 256 << 10
	// MaxClipSize bounds the plaintext of one clip.
	MaxClipSize = 25 << 20
	// MaxFrame bounds one encoded message.
	MaxFrame = 1 << 20
)

// Clip types. The content of a file clip is its name, a zero byte, then the
// file's bytes.
const (
	Text  = "text"
	Image = "image" // always PNG
	File  = "file"
)

// Clip is a clip's header and its first chunk. Whoever receives it asks for the
// other chunks with Need. The header is all the relay can see.
type Clip struct {
	ID      string `json:"id"`
	Origin  string `json:"origin"` // ID of the device that copied it
	Clock   int64  `json:"clock"`  // hybrid logical clock time
	Type    string `json:"type"`
	Size    int64  `json:"size"`    // plaintext size
	Sent    int64  `json:"sent"`    // when it was copied, unix ms
	Payload []byte `json:"payload"` // chunk 0, encrypted
}

// Chunks is the number of chunks the clip is split into.
func (c *Clip) Chunks() int { return int((c.Size + ChunkSize - 1) / ChunkSize) }

// AAD is authenticated with chunk index, so the relay can neither alter the
// header nor move a chunk to another clip or position.
func (c *Clip) AAD(index int) []byte {
	return fmt.Appendf(nil, "clipsync clip|%s|%s|%d|%s|%d|%d|%d", c.ID, c.Origin, c.Clock, c.Type, c.Size, c.Sent, index)
}

// Chunk carries one of a clip's later chunks (Index >= 1), encrypted.
type Chunk struct {
	ID      string `json:"id"`
	Index   int    `json:"index"`
	Payload []byte `json:"payload"`
}

// Need asks for chunks of a clip.
type Need struct {
	ID      string `json:"id"`
	Indexes []int  `json:"indexes"`
}

// Hello joins a relay room. The relay first replays what it stored after
// sequence number Since, or everything if Gen isn't the room's current
// generation (the relay restarted and lost its storage).
//
// The cursor is a relay sequence number and not a clip time because a device
// that copied things while offline has advanced its clock past clips it never
// received.
type Hello struct {
	Room  string `json:"room"`
	Gen   string `json:"gen,omitempty"`
	Since uint64 `json:"since,omitempty"`
}

// RosterAck is the Ack for a device list.
const RosterAck = "roster"

// Message is the only frame type. At most one of the fields before Seq is set.
type Message struct {
	Hello *Hello `json:"hello,omitempty"` // client → relay, first message
	Ready bool   `json:"ready,omitempty"` // relay → client: replay finished
	Clip  *Clip  `json:"clip,omitempty"`
	Ack   string `json:"ack,omitempty"` // relay → sender: has all of the clip with this ID, or RosterAck
	Chunk *Chunk `json:"chunk,omitempty"`
	Need  *Need  `json:"need,omitempty"`

	Roster  []byte `json:"roster,omitempty"`  // device list, encrypted with the group key
	Rekey   []byte `json:"rekey,omitempty"`   // new group, sealed to one device
	Join    []byte `json:"join,omitempty"`    // pairing: new device, encrypted with the invite code
	Welcome []byte `json:"welcome,omitempty"` // pairing: the group, sealed to the new device

	// Seq and Gen are the relay's replay cursor, set on messages it stores, on
	// Ready and on its answers.
	Seq uint64 `json:"seq,omitempty"`
	Gen string `json:"gen,omitempty"`
}

// Encode marshals a message.
func Encode(m *Message) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err) // Message has no field that can fail to marshal
	}
	return b
}

// Decode unmarshals a message.
func Decode(b []byte) (*Message, error) {
	var m Message
	return &m, json.Unmarshal(b, &m)
}
