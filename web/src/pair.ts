// The joining side of internal/pairing.
import { derive, equal, openFrom, publicKey, roomName, seal, toHex } from "./crypto.ts";
import { decode, encode, fromBase64, fromText, toText, type Bytes, type Group, type Message } from "./protocol.ts";
import { load, update } from "./state.ts";
import { relayUrl } from "./sync.ts";

export interface Invite {
  name: string; // of the inviter
  key: Bytes; // its public key
  code: Bytes;
}

export function parseInvite(link: string): Invite {
  const params = new URLSearchParams(link.trim().split("#")[1]);
  const field = (name: string, size: number) => {
    const b = fromBase64(params.get(name) ?? "");
    if (b.length !== size) throw new Error("bad size");
    return b;
  };
  try {
    return { name: params.get("name") || "your computer", key: field("key", 32), code: field("code", 16) };
  } catch {
    throw new Error("This pairing link is incomplete. Scan the code again, or copy the whole link.");
  }
}

/** Replaces this phone's group with the inviter's. */
export async function join({ key, code }: Invite) {
  const { id, name, priv } = load();
  const ws = new WebSocket(relayUrl());
  const timeout = setTimeout(() => ws.close(), 60_000);
  try {
    const group = await new Promise<Group>((resolve, reject) => {
      ws.onclose = () => reject(new Error("No answer. Is the pairing code still on your computer’s screen?"));
      ws.onopen = () => {
        ws.send(encode({ hello: { room: roomName(code, "clipsync pairing room") } } satisfies Message));
        const me = fromText(encode({ id, name, pub: publicKey(priv) }));
        ws.send(encode({ join: seal(derive(code, "clipsync join"), me) } satisfies Message));
      };
      ws.onmessage = (e) => {
        const { welcome } = decode<Message>(e.data);
        if (!welcome) return;
        try {
          const { sender, plaintext } = openFrom(priv, welcome, "clipsync welcome " + toHex(code));
          if (equal(sender, key)) resolve(decode(toText(plaintext)));
        } catch {
          // not from the inviter
        }
      };
    });
    update((s) => (s.group = group));
  } finally {
    clearTimeout(timeout);
    ws.close();
  }
}
