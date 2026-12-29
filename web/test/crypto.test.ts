import assert from "node:assert/strict";
import { test } from "node:test";

import { derive, equal, GroupKeys, open, openFrom, seal } from "../src/crypto.ts";
import { decode, fromText, toText, type Group } from "../src/protocol.ts";
import { vectors as v } from "./vectors.ts";

const keys = new GroupKeys(v.group_key);

test("derives the same keys as Go", () => {
  assert.equal(keys.room, v.room);
  assert.ok(equal(derive(v.group_key, "test", 16), v.derived));
});

test("opens what Go sealed", () => {
  const { payload, ...header } = v.clip.clip!;
  assert.equal(toText(keys.openChunk(header, 0, payload)), "chunk 0 ✓");
  assert.equal(toText(keys.openChunk(header, 1, v.chunk.chunk!.payload)), "chunk 1");
  assert.throws(() => keys.openChunk(header, 2, v.chunk.chunk!.payload));
  assert.throws(() => keys.openChunk({ ...header, clock: 43 }, 0, payload));
  assert.equal(toText(keys.openRoster(v.roster.roster!)), "roster");

  const { sender, plaintext } = openFrom(v.recipient, v.rekey.rekey!, "clipsync rekey " + v.room);
  assert.ok(equal(sender, v.sender));
  assert.equal(decode<Group>(toText(plaintext)).clock, 100);
  assert.throws(() => openFrom(v.recipient, v.rekey.rekey!, "other"));
});

test("opens what it sealed itself", () => {
  const box = seal(v.group_key, fromText("hi"));
  assert.equal(toText(open(v.group_key, box)), "hi");
  box[box.length - 1] ^= 1;
  assert.throws(() => open(v.group_key, box));
  assert.throws(() => open(v.group_key, box.subarray(0, 10)));
});
