import assert from "node:assert/strict";
import { beforeEach, mock, test } from "node:test";

import { GroupKeys } from "../src/crypto.ts";
import { chunkCount, CHUNK_SIZE, decode, encode, fromText, type Bytes, type Header, type Message } from "../src/protocol.ts";
import { load, update } from "../src/state.ts";
import { Sync } from "../src/sync.ts";
import { vectors as v } from "./vectors.ts";

// Just enough of a browser.
const storage = new Map<string, string>();
class FakeSocket {
  static last: FakeSocket;
  bufferedAmount = 0;
  sent: Message[] = [];
  onopen?: () => void;
  onmessage?: (e: { data: string }) => void;
  onclose?: () => void;
  constructor() {
    FakeSocket.last = this;
  }
  send(data: string) {
    this.sent.push(decode(data));
  }
  close() {
    this.onclose?.();
  }
}
Object.assign(globalThis, {
  localStorage: {
    getItem: (k: string) => storage.get(k) ?? null,
    setItem: (k: string, s: string) => storage.set(k, s),
  },
  document: { baseURI: "http://relay/app/", addEventListener() {} },
  addEventListener() {},
  WebSocket: FakeSocket,
});

const keys = new GroupKeys(v.group_key);
const relay = {
  send: (m: Message) => FakeSocket.last.onmessage!({ data: encode(m) }),
  /** Takes what the phone sent since the last call. */
  received: () => FakeSocket.last.sent.splice(0),
};

/** Seals a clip the way another device would. */
function sealed(id: string, clock: number, data: Bytes, type: Header["type"] = "text"): Message[] {
  const h: Header = { id, origin: "pc", clock, type, size: data.length, sent: 1 };
  return Array.from({ length: chunkCount(h) }, (_, index) => {
    const payload = keys.sealChunk(h, index, data.subarray(index * CHUNK_SIZE, (index + 1) * CHUNK_SIZE));
    return index === 0 ? { clip: { ...h, payload } } : { chunk: { id, index, payload } };
  });
}

let sync: Sync;
beforeEach(() => {
  mock.timers.reset();
  mock.timers.enable({ apis: ["setTimeout", "setInterval", "Date"], now: 1e12 });
  storage.clear();
  update((s) => {
    s.priv = v.recipient;
    s.group = { key: v.group_key, epoch: 1, devices: [{ id: "pc", name: "PC", pub: v.sender, added: "2026-01-01T00:00:00Z" }] };
  });
  sync = new Sync();
  sync.connect();
  welcome();
});

/** The relay accepts the connection. */
function welcome() {
  FakeSocket.last.onopen!();
  relay.send({ ready: true, gen: "g", seq: 0 });
}

test("orders clips and resumes where it left off", () => {
  relay.send({ ...sealed("b", 2, fromText("second"))[0], gen: "g", seq: 1 });
  relay.send({ ...sealed("a", 1, fromText("first"))[0], gen: "g", seq: 2 });
  relay.send(sealed("a", 1, fromText("first"))[0]);
  assert.deepEqual(sync.clips.map((c) => c.text), ["second", "first"]);
  assert.equal(load().clock, 2);
  sync.connect();
  FakeSocket.last.onopen!();
  assert.deepEqual(relay.received()[0].hello, { room: v.room, gen: "g", since: 2 });
  assert.deepEqual(new Sync().clips.map((c) => c.text), ["second", "first"]);
});

test("ignores forged clips", () => {
  const [m] = sealed("a", 5, fromText("x"));
  m.clip!.clock = 1000;
  relay.send(m);
  assert.equal(sync.clips.length, 0);
  assert.equal(load().clock, 0);
});

test("asks for missing chunks and puts them in order", () => {
  const data = new Uint8Array(2 * CHUNK_SIZE + 5).map((_, i) => i % 251);
  const [first, second, third] = sealed("big", 1, data, "image");
  relay.send(first);
  relay.send(third);
  relay.received();
  mock.timers.tick(5_000);
  assert.deepEqual(relay.received().at(-1), { need: { id: "big", indexes: [1] } });
  relay.send(second);
  assert.deepEqual(sync.clips[0].data, data);
  mock.timers.tick(5_000);
  assert.deepEqual(relay.received(), []);
});

test("splits files into name and contents", () => {
  relay.send(sealed("f", 1, fromText("a.txt\0body"), "file")[0]);
  assert.equal(sync.clips[0].text, "a.txt");
  assert.deepEqual(sync.clips[0].data, fromText("body"));
});

test("sends clips again until the relay has them", async () => {
  const data = new Uint8Array(CHUNK_SIZE + 1);
  FakeSocket.last.close();
  let done = "";
  sync.publish("image", { data }).then((id) => (done = id));
  sync.publish("text", { text: "hi" });
  for (let i = 0; i < 2; i++) {
    sync.connect();
    welcome();
    const [, image, text, chunk] = relay.received().sort((a, b) => Number(!!a.chunk) - Number(!!b.chunk));
    const { payload, ...header } = image.clip!;
    assert.equal(keys.openChunk(header, 0, payload).length, CHUNK_SIZE);
    assert.equal(keys.openChunk(header, 1, chunk.chunk!.payload).length, 1);
    assert.equal(text.clip!.clock, 2);
  }
  const [text, image] = sync.clips;
  relay.send({ ack: image.id });
  await Promise.resolve();
  assert.equal(done, image.id);
  // Texts are sent even after the app was closed.
  assert.deepEqual(new Sync().clips.map((c) => !!c.pending), [true, false]);
  relay.send({ ack: text.id });
  sync.connect();
  welcome();
  assert.equal(relay.received().length, 1); // hello
});

test("uploads at the pace of the connection", () => {
  FakeSocket.last.bufferedAmount = 10 * CHUNK_SIZE;
  sync.publish("image", { data: new Uint8Array(3 * CHUNK_SIZE) });
  sync.publish("text", { text: "quick" });
  relay.send({ need: { id: sync.clips[1].id, indexes: [0, 1, 2, 3] } }); // these are on their way already
  assert.deepEqual(relay.received().map((m) => m.clip?.type), [undefined, "image", "text"]);
  FakeSocket.last.bufferedAmount = 0;
  mock.timers.tick(50);
  assert.deepEqual(relay.received().map((m) => m.chunk?.index), [1, 2]);
});

test("moves to a new group key, but never back", () => {
  sync.publish("text", { text: "unsent" });
  const old = FakeSocket.last;
  relay.send({ rekey: v.rekey.rekey });
  assert.notEqual(FakeSocket.last, old);
  assert.equal(load().group!.epoch, 2);
  welcome();
  const [hello, clip] = relay.received();
  assert.notEqual(hello.hello!.room, v.room);
  assert.equal(clip.clip!.clock, 1); // sealed with the new key
  const { key } = load().group!;
  relay.send({ rekey: v.rekey.rekey });
  assert.deepEqual(load().group!.key, key);
});

test("keeps only small texts in storage", () => {
  relay.send(sealed("long", 1, fromText("x".repeat(20_000)))[0]);
  relay.send(sealed("image", 2, new Uint8Array(3), "image")[0]);
  assert.equal(sync.clips[1].text!.length, 20_000);
  assert.deepEqual(new Sync().clips.map((c) => [c.id, c.text, c.data, c.url]), [
    ["image", undefined, undefined, undefined],
    ["long", undefined, undefined, undefined],
  ]);
});

test("forgets the oldest clips and images", () => {
  for (let i = 1; i <= 101; i++) relay.send(sealed(`c${i}`, i, new Uint8Array(1), "image")[0]);
  assert.equal(sync.clips.length, 100);
  assert.equal(sync.clips.filter((c) => c.data).length, 20);
  assert.equal(sync.clips.at(-1)!.id, "c2");
});
