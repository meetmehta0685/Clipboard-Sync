import assert from "node:assert/strict";
import { beforeEach, mock, test } from "node:test";

import { derive, GroupKeys, open, roomName } from "../src/crypto.ts";
import { chunkCount, CHUNK_SIZE, decode, encode, fromText, toText, type Bytes, type Device, type Header, type Message } from "../src/protocol.ts";
import { join, parseInvite } from "../src/pair.ts";
import { forget, load, setGroup, update } from "../src/state.ts";
import { Sync } from "../src/sync.ts";
import { vectors as v } from "./vectors.ts";

// Just enough of a browser.
let reloads = 0;
let storageEvent = (_: { key: string }) => {}; // tells the newest Sync what another tab did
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
    removeItem: (k: string) => storage.delete(k),
  },
  document: { baseURI: "http://relay/app/", addEventListener() {} },
  addEventListener: (_: string, f: typeof storageEvent) => (storageEvent = f),
  location: { reload: () => reloads++ },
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
  const h: Header = { id, origin: "pc", clock, type, size: data.length, sent: clock };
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
    s.group = { key: v.group_key, clock: 0, devices: [{ id: "pc", name: "PC", pub: v.sender, added: "2026-01-01T00:00:00Z" }] };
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
  relay.received();
  relay.send({ ...first, gen: "g", seq: 7 });
  assert.deepEqual(relay.received(), [{ need: { id: "big", indexes: [1, 2] } }]);
  relay.send(third);
  mock.timers.tick(5_000);
  assert.deepEqual(relay.received().at(-1), { need: { id: "big", indexes: [1] } });
  relay.send(second);
  assert.deepEqual(sync.clips[0].data, data);
  assert.equal(load().seq, 7); // and not while the clip was incomplete
  mock.timers.tick(5_000);
  assert.deepEqual(relay.received(), []);
});

test("splits files into name and contents", () => {
  relay.send(sealed("f", 1, fromText("a.txt\0body"), "file")[0]);
  assert.equal(sync.clips[0].text, "a.txt");
  assert.deepEqual(sync.clips[0].data, fromText("body"));
});

test("asks again after a long time offline", () => {
  relay.send(sealed("big", 1, new Uint8Array(CHUNK_SIZE + 1), "image")[0]);
  FakeSocket.last.close();
  mock.timers.tick(3_600_000);
  sync.connect();
  welcome();
  relay.received();
  mock.timers.tick(5_000);
  assert.deepEqual(relay.received().at(-1), { need: { id: "big", indexes: [1] } });
});

test("sends clips again until the relay has them", async () => {
  FakeSocket.last.close();
  let done = "";
  sync.publish("image", { data: new Uint8Array(CHUNK_SIZE + 1) }).then((id) => (done = id));
  mock.timers.tick(1);
  sync.publish("text", { text: "hi" });
  for (let i = 0; i < 2; i++) {
    sync.connect();
    welcome();
    const [, image, text, ...rest] = relay.received();
    const { payload, ...header } = image.clip!;
    assert.equal(keys.openChunk(header, 0, payload).length, CHUNK_SIZE);
    assert.equal(text.clip!.clock, 1e12 + 1); // the time, and later than the image
    assert.equal(rest.length, 0);
    relay.send({ need: { id: header.id, indexes: [0, 1, 2] } });
    const chunks = relay.received();
    assert.equal(chunks.length, 1);
    assert.equal(keys.openChunk(header, 1, chunks[0].chunk!.payload).length, 1);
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
  sync.publish("image", { data: new Uint8Array(3 * CHUNK_SIZE) });
  const need = { need: { id: sync.clips[0].id, indexes: [1, 2] } };
  relay.received();
  FakeSocket.last.bufferedAmount = 10 * CHUNK_SIZE;
  relay.send(need);
  relay.send(need);
  sync.publish("text", { text: "quick" });
  assert.deepEqual(relay.received().map((m) => m.clip?.type), ["text"]);
  FakeSocket.last.bufferedAmount = 0;
  mock.timers.tick(50);
  assert.deepEqual(relay.received().map((m) => m.chunk?.index), [1, 2]);
});

test("moves to a new group key", () => {
  sync.publish("text", { text: "unsent" });
  sync.publish("image", { data: new Uint8Array(CHUNK_SIZE + 1) });
  relay.send({ ack: sync.clips.find((c) => c.data)!.id });
  const old = FakeSocket.last;
  relay.send(v.rekey);
  assert.notEqual(FakeSocket.last, old);
  assert.equal(load().clock, 1e12 + 1); // our clips are later than the group's
  welcome();
  const [hello, ...clips] = relay.received();
  assert.notEqual(hello.hello!.room, v.room);
  assert.deepEqual(clips.map((m) => m.clip!.type).sort(), ["image", "text"]); // sealed with the new key
  relay.send(v.rekey); // means nothing in the new group
  assert.equal(load().group!.devices.length, 0);
  assert.equal(relay.received().length, 0);
});

test("joins a group", async () => {
  update((s) => (s.clock = 500));
  const base64 = (b: Uint8Array) => Buffer.from(b).toString("base64url");
  const invite = parseInvite(`http://relay/#name=My+PC&key=${base64(v.sender)}&code=${base64(v.code)}`);
  assert.equal(invite.name, "My PC");
  const joined = join(invite);
  FakeSocket.last.onopen!();
  const [hello, { join: box }] = relay.received();
  assert.equal(hello.hello!.room, roomName(v.code, "clipsync pairing room"));
  const me = decode<Device>(toText(open(derive(v.code, "clipsync join"), box!)));
  assert.equal(me.id, load().id);
  relay.send({ welcome: v.rekey.rekey }); // not an answer to this invite
  relay.send(v.welcome);
  await joined;
  assert.equal(load().clock, 100);
  await assert.rejects(() => {
    const again = join(invite);
    FakeSocket.last.close();
    return again;
  });
  assert.throws(() => parseInvite("http://relay/#name=x&key=AAAA"));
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

test("shows new clips first even if a device's time is wrong", () => {
  for (let i = 1; i <= 100; i++) relay.send(sealed(`c${i}`, 2e12 + i, fromText("x"))[0]);
  sync.publish("text", { text: "mine" }); // our time is behind
  assert.equal(sync.clips[0].text, "mine");
});

test("follows what another tab does", () => {
  relay.send(sealed("a", 1, fromText("one"))[0]);
  relay.send(sealed("i", 2, new Uint8Array(3), "image")[0]);
  const here = sync;
  const notifyHere = storageEvent;
  const there = new Sync();
  there.publish("text", { text: "from the other tab" });
  notifyHere({ key: "clipsync:v2:clips" });
  assert.deepEqual(here.clips.map((c) => [c.text, !!c.pending, !!c.data]), [
    ["from the other tab", true, false],
    [undefined, false, true],
    ["one", false, false],
  ]);

  there.clear();
  relay.send(sealed("b", 4, fromText("later"))[0]); // before the event gets here
  assert.deepEqual(here.clips.map((c) => c.text), ["later"]);

  const old = FakeSocket.last;
  notifyHere({ key: "clipsync:v2" });
  assert.equal(FakeSocket.last, old);
  update((s) => (s.group!.key = v.recipient));
  notifyHere({ key: "clipsync:v2" });
  assert.notEqual(FakeSocket.last, old);

  forget();
  load(); // the other tab has reloaded already
  notifyHere({ key: "clipsync:v2" });
  assert.equal(reloads, 1);
});

test("frees every image it no longer shows", (t) => {
  const made = t.mock.method(URL, "createObjectURL");
  const freed = t.mock.method(URL, "revokeObjectURL");
  for (let i = 25; i > 0; i--) relay.send(sealed(`c${i}`, i, new Uint8Array(1), "image")[0]);
  assert.equal(made.mock.callCount() - freed.mock.callCount(), 20);
});

/** Joins another group, with its clock at 100, like the Pair button does. */
function switchGroup() {
  setGroup({ ...load().group!, key: v.group_key, clock: 100 });
  sync.switchGroup();
  welcome();
  relay.received();
}

test("keeps the old group's clips out of the new one", () => {
  sync.publish("image", { data: new Uint8Array(3 * CHUNK_SIZE) });
  relay.send({ ack: sync.clips[0].id });
  switchGroup();
  relay.send(v.rekey); // someone in the new group removed a device
  welcome();
  assert.equal(relay.received().filter((m) => m.clip).length, 0);
});

test("shows the new group's clips above the old one's", () => {
  for (let i = 1; i <= 100; i++) relay.send(sealed(`c${i}`, 2e12 + i, fromText("x"))[0]); // a device's time is wrong
  switchGroup();
  relay.send(sealed("new", 1e12, fromText("new"))[0]);
  assert.equal(sync.clips[0].text, "new");
});

test("sends a large text again under a new key", () => {
  sync.publish("text", { text: "x".repeat(CHUNK_SIZE + 1) });
  relay.send({ ack: sync.clips[0].id });
  relay.send(v.rekey);
  welcome();
  assert.equal(relay.received().filter((m) => m.clip).length, 1);
});

test("keeps the old group's clips below in every tab", () => {
  relay.send(sealed("old", 2e12, fromText("old"))[0]);
  const here = FakeSocket.last;
  new Sync().switchGroup();
  here.onmessage!({ data: encode(sealed("new", 1e12, fromText("new"))[0]) }); // before the event gets here
  assert.deepEqual(sync.clips.map((c) => c.text), ["new", "old"]);
});
