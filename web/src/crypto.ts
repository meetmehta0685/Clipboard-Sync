// The parts of internal/crypto that a phone needs. test/crypto.test.ts checks
// them against the Go code.
//
// Browsers have no XChaCha20-Poly1305, and their crypto.subtle is missing over
// plain http, so this uses the @noble libraries throughout.
import { xchacha20poly1305 } from "@noble/ciphers/chacha.js";
import { x25519 } from "@noble/curves/ed25519.js";
import { hkdf } from "@noble/hashes/hkdf.js";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex, concatBytes, randomBytes } from "@noble/hashes/utils.js";

import { fromText, type Bytes, type Header } from "./protocol.ts";

const KEY_SIZE = 32;
const NONCE_SIZE = 24;

export const toHex = bytesToHex;
export const randomId = () => bytesToHex(randomBytes(16));
export const newPrivateKey = () => x25519.utils.randomSecretKey() as Bytes;
export const publicKey = (priv: Bytes) => x25519.getPublicKey(priv) as Bytes;

export function derive(secret: Bytes, purpose: string, size = KEY_SIZE, salt?: Bytes): Bytes {
  return hkdf(sha256, secret, salt, fromText(purpose), size) as Bytes;
}

export function seal(key: Bytes, plaintext: Bytes, aad?: Bytes): Bytes {
  const nonce = randomBytes(NONCE_SIZE);
  return concatBytes(nonce, xchacha20poly1305(key, nonce, aad).encrypt(plaintext)) as Bytes;
}

/** Throws if the box is corrupt, forged or meant for someone else. */
export function open(key: Bytes, box: Bytes, aad?: Bytes): Bytes {
  return xchacha20poly1305(key, box.subarray(0, NONCE_SIZE), aad).decrypt(box.subarray(NONCE_SIZE)) as Bytes;
}

export const roomName = (secret: Bytes, purpose: string) => bytesToHex(derive(secret, purpose, 16));

/** The keys derived from a group's key. */
export class GroupKeys {
  readonly room: string;
  readonly #clips: Bytes;
  readonly #roster: Bytes;

  constructor(key: Bytes) {
    this.room = roomName(key, "clipsync room");
    this.#clips = derive(key, "clipsync clips");
    this.#roster = derive(key, "clipsync roster");
  }

  sealChunk(h: Header, index: number, data: Bytes): Bytes {
    return seal(this.#clips, data, aad(h, index));
  }

  openChunk(h: Header, index: number, payload: Bytes): Bytes {
    return open(this.#clips, payload, aad(h, index));
  }

  openRoster(box: Bytes): Bytes {
    return open(this.#roster, box);
  }
}

function aad(h: Header, index: number): Bytes {
  return fromText(["clipsync clip", h.id, h.origin, h.clock, h.type, h.size, h.sent, index].join("|"));
}

/** Decrypts what crypto.SealTo made. The caller must check the sender. */
export function openFrom(priv: Bytes, box: Bytes, context: string): { sender: Bytes; plaintext: Bytes } {
  const header = box.subarray(0, 2 * KEY_SIZE);
  const ephemeral = header.subarray(0, KEY_SIZE);
  const sender = header.subarray(KEY_SIZE);
  const secret = concatBytes(x25519.getSharedSecret(priv, ephemeral), x25519.getSharedSecret(priv, sender)) as Bytes;
  const key = derive(secret, context, KEY_SIZE, concatBytes(header, publicKey(priv)) as Bytes);
  return { sender, plaintext: open(key, box.subarray(2 * KEY_SIZE)) };
}

export const equal = (a: Bytes, b: Bytes) => bytesToHex(a) === bytesToHex(b);
