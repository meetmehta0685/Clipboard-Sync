// What the Go tests wrote; see vectors_test.go there.
import { readFileSync } from "node:fs";

import { decode, fromBase64, type Bytes, type Message } from "../src/protocol.ts";

const raw = decode<any>(readFileSync(new URL("../../internal/crypto/testdata/vectors.json", import.meta.url), "utf8"));
for (const name of ["group_key", "recipient", "sender", "derived", "code"]) raw[name] = fromBase64(raw[name]);

export const vectors: {
  group_key: Bytes;
  room: string;
  clip: Message;
  chunk: Message;
  roster: Message;
  recipient: Bytes;
  sender: Bytes;
  rekey: Message;
  code: Bytes;
  welcome: Message;
  derived: Bytes;
} = raw;
