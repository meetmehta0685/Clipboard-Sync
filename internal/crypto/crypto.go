// Package crypto holds all of ClipSync's cryptography.
//
//   - Every device has a long-term X25519 identity key.
//   - A group shares one symmetric key. Everything else is derived from it.
//   - Clips are encrypted with XChaCha20-Poly1305, with their header as
//     associated data.
//   - The group key is handed to a device sealed to its identity key.
//
// web/src/crypto.ts mirrors this package; vectors_test.go checks the two
// against each other.
package crypto

import (
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/meetmehta0685/Clipboard-Sync/internal/protocol"
)

// KeySize is the size of every key, symmetric or X25519.
const KeySize = 32

// errDecrypt means a message is corrupt, forged or meant for someone else.
var errDecrypt = errors.New("message authentication failed")

// NewIdentity generates a device's X25519 keypair.
func NewIdentity() *ecdh.PrivateKey {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err) // only fails if the system has no randomness
	}
	return k
}

// Derive expands a secret into a key for one purpose.
func Derive(secret []byte, purpose string, size int) []byte {
	return deriveSalted(secret, nil, purpose, size)
}

func deriveSalted(secret, salt []byte, purpose string, size int) []byte {
	k, err := hkdf.Key(sha256.New, secret, salt, purpose, size)
	if err != nil {
		panic(err) // only fails for absurd sizes
	}
	return k
}

func aead(key []byte) cipher.AEAD {
	a, err := chacha20poly1305.NewX(key)
	if err != nil {
		panic(err) // only fails for a wrong key size
	}
	return a
}

// Seal encrypts plaintext under a random nonce, which it prepends.
func Seal(key, plaintext, aad []byte) []byte {
	nonce := make([]byte, chacha20poly1305.NonceSizeX, chacha20poly1305.NonceSizeX+len(plaintext)+chacha20poly1305.Overhead)
	_, _ = rand.Read(nonce) // never fails
	return aead(key).Seal(nonce, nonce, plaintext, aad)
}

// Open decrypts a box made by Seal.
func Open(key, box, aad []byte) ([]byte, error) {
	if len(box) < chacha20poly1305.NonceSizeX {
		return nil, errDecrypt
	}
	nonce, ct := box[:chacha20poly1305.NonceSizeX], box[chacha20poly1305.NonceSizeX:]
	pt, err := aead(key).Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, errDecrypt
	}
	return pt, nil
}

// GroupKey is the secret shared by every device in a group.
type GroupKey []byte

// NewGroupKey generates a random group key.
func NewGroupKey() GroupKey {
	k := make(GroupKey, KeySize)
	_, _ = rand.Read(k) // never fails
	return k
}

// Room names the group's relay room. Knowing the name is what admits a device
// to the room, and it reveals nothing about the key.
func (k GroupKey) Room() string { return hex.EncodeToString(Derive(k, "clipsync room", 16)) }

func (k GroupKey) clipKey() []byte   { return Derive(k, "clipsync clips", KeySize) }
func (k GroupKey) rosterKey() []byte { return Derive(k, "clipsync roster", KeySize) }

// SealChunk encrypts chunk index of a clip. The header must be final.
func (k GroupKey) SealChunk(c *protocol.Clip, index int, data []byte) []byte {
	return Seal(k.clipKey(), data, c.AAD(index))
}

// OpenChunk decrypts chunk index of a clip.
func (k GroupKey) OpenChunk(c *protocol.Clip, index int, payload []byte) ([]byte, error) {
	return Open(k.clipKey(), payload, c.AAD(index))
}

// SealRoster encrypts a device list for the group.
func (k GroupKey) SealRoster(roster []byte) []byte { return Seal(k.rosterKey(), roster, nil) }

// OpenRoster decrypts a device list.
func (k GroupKey) OpenRoster(box []byte) ([]byte, error) { return Open(k.rosterKey(), box, nil) }

// SealTo encrypts plaintext so that only the holder of the recipient's key can
// read it, and can tell who sent it. The key mixes an ephemeral-static DH with
// a static-static one, which only the sender and the recipient can compute.
//
//	box = ephemeral public key || sender public key || Seal(key, plaintext)
func SealTo(sender *ecdh.PrivateKey, recipient, plaintext []byte, context string) ([]byte, error) {
	to, err := ecdh.X25519().NewPublicKey(recipient)
	if err != nil {
		return nil, err
	}
	eph := NewIdentity()
	dh1, err := eph.ECDH(to)
	if err != nil {
		return nil, err
	}
	dh2, err := sender.ECDH(to)
	if err != nil {
		return nil, err
	}
	header := append(eph.PublicKey().Bytes(), sender.PublicKey().Bytes()...)
	key := sealedKey(dh1, dh2, header, recipient, context)
	return append(header, Seal(key, plaintext, nil)...), nil
}

// OpenFrom decrypts a box made by SealTo and returns the sender's public key,
// which the caller must check.
func OpenFrom(me *ecdh.PrivateKey, box []byte, context string) (sender, plaintext []byte, err error) {
	if len(box) < 2*KeySize {
		return nil, nil, errDecrypt
	}
	header, sealed := box[:2*KeySize], box[2*KeySize:]
	eph, err := ecdh.X25519().NewPublicKey(header[:KeySize])
	if err != nil {
		return nil, nil, err
	}
	from, err := ecdh.X25519().NewPublicKey(header[KeySize:])
	if err != nil {
		return nil, nil, err
	}
	dh1, err := me.ECDH(eph)
	if err != nil {
		return nil, nil, err
	}
	dh2, err := me.ECDH(from)
	if err != nil {
		return nil, nil, err
	}
	plaintext, err = Open(sealedKey(dh1, dh2, header, me.PublicKey().Bytes(), context), sealed, nil)
	return from.Bytes(), plaintext, err
}

func sealedKey(dh1, dh2, header, recipient []byte, context string) []byte {
	return deriveSalted(slices.Concat(dh1, dh2), slices.Concat(header, recipient), context, KeySize)
}
