package lan

import (
	"bufio"
	"bytes"
	"crypto/ecdh"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/flynn/noise"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// Noise_IK: the initiator knows the responder's key from the group's device
// list, so one round trip authenticates both.
var suite = noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s)

const tagSize = 16

// secureConn carries frames over an encrypted connection. A frame is its
// length followed by its bytes, cut into Noise records, which can't exceed
// 64 KiB; a record is again its length followed by its ciphertext.
type secureConn struct {
	net.Conn
	peerID     string
	r          *bufio.Reader
	send, recv *noise.CipherState
	plain      bytes.Buffer // decrypted but not yet read
}

// handshake authenticates both ends of conn and tells the peer our ID. It
// initiates if peerKey is given and responds if not. authorize decides whether
// the peer's ID and key are acceptable.
func handshake(conn net.Conn, identity *ecdh.PrivateKey, id, room string, peerKey []byte, authorize func(id string, key []byte) bool) (*secureConn, error) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer conn.SetDeadline(time.Time{})
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   suite,
		Pattern:       noise.HandshakeIK,
		Initiator:     peerKey != nil,
		Prologue:      []byte("clipsync lan|" + room),
		StaticKeypair: noise.DHKey{Private: identity.Bytes(), Public: identity.PublicKey().Bytes()},
		PeerStatic:    peerKey,
	})
	if err != nil {
		return nil, err
	}
	c := &secureConn{Conn: conn, r: bufio.NewReader(conn)}
	send := func() (err error) {
		var msg []byte
		if msg, c.send, c.recv, err = hs.WriteMessage(nil, []byte(id)); err != nil {
			return err
		}
		_, err = conn.Write(appendRecord(nil, msg))
		return err
	}
	receive := func() error {
		msg, err := c.readRecord()
		if err != nil {
			return err
		}
		var peerID []byte
		if peerID, c.send, c.recv, err = hs.ReadMessage(nil, msg); err != nil {
			return err
		}
		c.peerID = string(peerID)
		if !authorize(c.peerID, hs.PeerStatic()) {
			return fmt.Errorf("peer %q is not who we expected", c.peerID)
		}
		return nil
	}
	if peerKey != nil {
		if err := send(); err != nil {
			return nil, err
		}
		return c, receive()
	}
	if err := receive(); err != nil {
		return nil, err
	}
	err = send()
	c.send, c.recv = c.recv, c.send // Noise returns the initiator's sending key first
	return c, err
}

func appendRecord(b, record []byte) []byte {
	return append(binary.BigEndian.AppendUint16(b, uint16(len(record))), record...)
}

func (c *secureConn) readRecord() ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(c.r, size[:]); err != nil {
		return nil, err
	}
	record := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(c.r, record)
	return record, err
}

func (c *secureConn) writeFrame(b []byte) error {
	frame := append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
	var out []byte
	for len(frame) > 0 {
		n := min(len(frame), noise.MaxMsgLen-tagSize)
		record, err := c.send.Encrypt(nil, nil, frame[:n])
		if err != nil {
			return err
		}
		out = appendRecord(out, record)
		frame = frame[n:]
	}
	_ = c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := c.Write(out)
	return err
}

func (c *secureConn) readFrame() ([]byte, error) {
	size, err := c.next(4)
	if err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size)
	if n > protocol.MaxFrame {
		return nil, errors.New("frame too large")
	}
	return c.next(int(n))
}

// next returns the next n decrypted bytes, valid until the following call.
func (c *secureConn) next(n int) ([]byte, error) {
	for c.plain.Len() < n {
		record, err := c.readRecord()
		if err != nil {
			return nil, err
		}
		plain, err := c.recv.Decrypt(nil, nil, record)
		if err != nil {
			return nil, err
		}
		c.plain.Write(plain)
	}
	return c.plain.Next(n), nil
}
