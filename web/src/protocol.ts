// The messages of internal/protocol. Go sends byte fields as base64 strings;
// encode and decode turn those into Uint8Arrays.

export type Bytes = Uint8Array<ArrayBuffer>;

export const CHUNK_SIZE = 256 * 1024;
export const MAX_CLIP_SIZE = 25 * 1024 * 1024;

export interface Header {
  id: string;
  origin: string; // ID of the device that copied it
  clock: number; // hybrid logical clock time
  type: "text" | "image" | "file";
  size: number;
  sent: number; // unix ms
}

export interface Chunk {
  id: string;
  index: number;
  payload: Bytes;
}

export interface Message {
  hello?: { room: string; gen?: string; since?: number };
  ready?: boolean;
  clip?: Header & { payload: Bytes };
  ack?: string;
  chunk?: Chunk;
  need?: { id: string; indexes: number[] };
  roster?: Bytes;
  rekey?: Bytes;
  join?: Bytes;
  welcome?: Bytes;
  seq?: number;
  gen?: string;
}

export interface Device {
  id: string;
  name: string;
  pub: Bytes;
  added: string;
}

export interface Group {
  key: Bytes;
  clock: number; // latest clip time seen
  devices: Device[];
}

export const chunkCount = (h: Header) => Math.ceil(h.size / CHUNK_SIZE);

const byteFields = new Set(["payload", "roster", "rekey", "join", "welcome", "key", "pub", "priv"]);

export function encode(value: unknown): string {
  return JSON.stringify(value, (_, v) => (v instanceof Uint8Array ? toBase64(v) : v));
}

export function decode<T>(json: string): T {
  return JSON.parse(json, (k, v) => (byteFields.has(k) && typeof v === "string" ? fromBase64(v) : v));
}

export function toBase64(b: Uint8Array): string {
  let s = "";
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000));
  return btoa(s);
}

/** Accepts the standard and the URL alphabet, padded or not. */
export function fromBase64(s: string): Bytes {
  return Uint8Array.from(atob(s.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0));
}

const decoder = new TextDecoder("utf-8", { ignoreBOM: true });
export const toText = (b: Uint8Array) => decoder.decode(b);
export const fromText = (s: string): Bytes => new TextEncoder().encode(s);
