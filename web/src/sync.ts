// The phone's counterpart of internal/engine. It talks only to the relay and
// leaves the clipboard to the user.
import { equal, GroupKeys, openFrom, randomId } from "./crypto.ts";
import { chunkCount, CHUNK_SIZE, decode, encode, fromText, MAX_CLIP_SIZE, toText, type Bytes, type Chunk, type Device, type Group, type Header, type Message } from "./protocol.ts";
import { addDevices, load, isForgotten, loadClips, onStored, saveClips, setGroup, update, type Clip } from "./state.ts";

/** Clips kept in the list, and how many of those keep their images and files. */
const MAX_CLIPS = 100;
const MAX_MEDIA = 20;

const STALL_AFTER = 2_000;
const GIVE_UP_AFTER = 10 * 60_000;

/** The relay that serves this app. */
export const relayUrl = () => new URL("ws", document.baseURI).href.replace(/^http/, "ws");

export type Status = "offline" | "connecting" | "online";

interface Partial {
  header: Header;
  chunks: (Bytes | undefined)[];
  arrived: number; // when the last chunk did
}

export class Sync {
  status: Status = "offline";
  clips = loadClips();

  #keys?: GroupKeys;
  #ws?: WebSocket;
  #retry?: ReturnType<typeof setTimeout>;
  #backoff = 500;
  #hiddenAt = 0;
  #partials = new Map<string, Partial>();
  #uploads = new Map<string, { clip: Clip; data: Bytes; index: number }>(); // chunks waiting to be sent
  #sent = new Map<string, (id: string) => void>(); // resolves publish, by clip ID
  #listeners = new Set<() => void>();
  #version = 0;
  #cursor?: { gen: string; seq: number }; // the last relay message handled

  constructor() {
    setInterval(() => this.#requestMissing(), STALL_AFTER / 2);
    onStored(
      () => {
        if (isForgotten()) return location.reload();
        const { group } = load();
        if (group && new GroupKeys(group.key).room !== this.#keys?.room) this.connect();
      },
      () => this.#show(this.#stored()),
    );
    // Phones cut connections in the background without telling us.
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) this.#hiddenAt = Date.now();
      else if (this.status !== "online" || Date.now() - this.#hiddenAt > 30_000) this.connect();
    });
  }

  // For useSyncExternalStore.
  subscribe = (listener: () => void) => {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  };
  version = () => this.#version;

  #changed(status = this.status) {
    this.status = status;
    this.#version++;
    for (const listener of this.#listeners) listener();
  }

  /** Connects to the group's room, replacing any connection there is. */
  connect() {
    clearTimeout(this.#retry);
    const old = this.#ws;
    this.#ws = undefined; // so that its onclose does nothing
    old?.close();
    this.#uploads.clear();
    const { group, gen, seq } = load();
    if (!group) return;
    const keys = new GroupKeys(group.key);
    if (keys.room !== this.#keys?.room) this.#partials.clear(); // the rest won't come
    this.#keys = keys;

    const ws = new WebSocket(relayUrl());
    this.#ws = ws;
    this.#changed("connecting");
    ws.onopen = () => ws.send(encode({ hello: { room: keys.room, gen, since: seq } } satisfies Message));
    ws.onmessage = (e) => {
      if (this.#ws === ws) this.#handle(decode(e.data));
    };
    ws.onclose = () => {
      if (this.#ws !== ws) return;
      this.#changed("offline");
      this.#retry = setTimeout(() => this.connect(), this.#backoff);
      this.#backoff = Math.min(this.#backoff * 2, 30_000);
    };
  }

  /** Connects to the group this phone just joined. */
  switchGroup() {
    // The old one's clips aren't for the new one. Its clock may be behind, so
    // they get one that sorts them below whatever comes.
    this.#save(this.#stored().map((c) => ({ ...c, clock: 0, pending: undefined })));
    this.connect();
  }

  #send(m: Message) {
    this.#ws!.send(encode(m));
  }

  #handle(m: Message) {
    if (m.ready) {
      this.#backoff = 500;
      this.#changed("online");
      for (const clip of this.clips.filter((c) => c.pending).reverse()) this.#announce(clip);
    } else if (m.ack) {
      this.#save(this.#stored().map((c) => (c.id === m.ack ? { ...c, pending: undefined } : c)));
      this.#sent.get(m.ack)?.(m.ack);
      this.#sent.delete(m.ack);
    } else if (m.clip) {
      const { payload, ...header } = m.clip;
      this.#onClip(header, payload);
    } else if (m.chunk) {
      this.#onChunk(m.chunk);
    } else if (m.need) {
      const { id, indexes } = m.need;
      const clip = this.clips.find((c) => c.id === id);
      const data = clip && plaintext(clip);
      if (data) this.#queueChunks(clip, data, indexes);
    } else if (m.roster) {
      this.#onRoster(m.roster);
    } else if (m.rekey) {
      this.#onRekey(m.rekey);
    }
    if (m.gen) this.#cursor = { gen: m.gen, seq: m.seq ?? 0 };
    // After a restart, the relay must repeat the clips that weren't complete.
    if (this.#cursor && this.#partials.size === 0) {
      const { gen, seq } = this.#cursor;
      this.#cursor = undefined;
      update((s) => {
        if (s.gen !== gen || s.seq < seq) Object.assign(s, { gen, seq });
      });
    }
  }

  #onClip(header: Header, payload: Bytes) {
    if (this.clips.some((c) => c.id === header.id && plaintext(c)) || this.#partials.has(header.id)) return;
    if (header.size <= 0 || header.size > MAX_CLIP_SIZE) return;
    const first = attempt(() => this.#keys!.openChunk(header, 0, payload));
    if (!first) return;
    // Only now is the header known to be genuine.
    update((s) => (s.clock = Math.max(s.clock, header.clock)));
    const chunks = new Array<Bytes | undefined>(chunkCount(header)).fill(undefined);
    chunks[0] = first;
    const p: Partial = { header, chunks, arrived: Date.now() };
    this.#partials.set(header.id, p);
    if (chunks.length > 1) this.#need(p);
    else this.#finish(header.id);
  }

  #onChunk({ id, index, payload }: Chunk) {
    const p = this.#partials.get(id);
    if (!p || !(index in p.chunks) || p.chunks[index]) return;
    const data = attempt(() => this.#keys!.openChunk(p.header, index, payload));
    if (!data) return;
    p.chunks[index] = data;
    p.arrived = Date.now();
    this.#finish(id);
  }

  /** Adds a clip to the list if it is complete. */
  #finish(id: string) {
    const { header, chunks } = this.#partials.get(id)!;
    if (chunks.includes(undefined)) return;
    this.#partials.delete(id);
    const data = join(chunks as Bytes[]);
    if (data.length !== header.size) return;
    if (header.type === "text") return this.#add({ ...header, text: toText(data) });
    if (header.type === "image") return this.#add({ ...header, data });
    const end = data.indexOf(0);
    if (end >= 0) this.#add({ ...header, text: toText(data.subarray(0, end)), data: data.subarray(end + 1) });
  }

  #need({ header, chunks }: Partial) {
    this.#send({ need: { id: header.id, indexes: chunks.flatMap((c, i) => (c ? [] : [i])) } });
  }

  /** Asks for the chunks of clips that stopped arriving. */
  #requestMissing() {
    for (const [id, p] of this.#partials) {
      if (this.status !== "online") p.arrived = Date.now(); // nobody to ask, so don't give up
      const idle = Date.now() - p.arrived;
      if (idle > GIVE_UP_AFTER) this.#partials.delete(id);
      else if (idle > STALL_AFTER) this.#need(p);
    }
  }

  #onRoster(box: Bytes) {
    const roster = attempt(() => this.#keys!.openRoster(box));
    if (!roster) return;
    update((s) => s.group && addDevices(s.group, decode<Device[]>(toText(roster))));
    this.#changed();
  }

  #onRekey(box: Bytes) {
    const { id, priv, group, clock } = load();
    const opened = attempt(() => openFrom(priv, box, "clipsync rekey " + this.#keys!.room));
    if (!opened || !group?.devices.some((d) => equal(d.pub, opened.sender))) return;
    const next = decode<Group>(toText(opened.plaintext));
    setGroup(next, Math.max(clock, next.clock));
    // Whoever hadn't received all of a large clip needs it under the new key.
    // Those from before this group have no clock.
    this.#save(this.#stored().map((c) => (c.origin === id && c.clock > 0 && c.size > CHUNK_SIZE && plaintext(c) ? { ...c, pending: true } : c)));
    this.connect();
  }

  /** Sends a clip and returns its ID once the relay has it. */
  publish(type: Header["type"], content: { text?: string; data?: Bytes }): Promise<string> {
    const { id: origin } = load();
    const clip: Clip = { id: randomId(), origin, clock: 0, type, size: 0, sent: Date.now(), pending: true, ...content };
    clip.size = plaintext(clip)!.length;
    if (clip.size > MAX_CLIP_SIZE) throw new Error("That is over the limit of 25 MB.");
    // Time makes this clip beat older ones that we haven't received yet.
    clip.clock = update((s) => (s.clock = Math.max(s.clock + 1, Date.now()))).clock;
    this.#add(clip);
    if (this.status === "online") this.#announce(clip);
    return new Promise((resolve) => this.#sent.set(clip.id, resolve));
  }

  /** Sends a clip's header and first chunk. The relay asks for the others. */
  #announce(clip: Clip) {
    const data = plaintext(clip);
    if (!data) return;
    const { id, origin, clock, type, size, sent } = clip;
    const header: Header = { id, origin, clock, type, size, sent };
    this.#send({ clip: { ...header, payload: this.#keys!.sealChunk(header, 0, data.subarray(0, CHUNK_SIZE)) } });
  }

  #queueChunks(clip: Clip, data: Bytes, indexes: number[]) {
    for (const index of indexes) {
      if (index > 0 && index < chunkCount(clip)) this.#uploads.set(`${clip.id} ${index}`, { clip, data, index });
    }
    this.#sendChunks();
  }

  /** Sends queued chunks at the connection's pace, so text can go in between. */
  #sendChunks() {
    for (const [key, { clip, data, index }] of this.#uploads) {
      if (this.status !== "online") return;
      if (this.#ws!.bufferedAmount > 2 * CHUNK_SIZE) {
        setTimeout(() => this.#sendChunks(), 50);
        return;
      }
      this.#uploads.delete(key);
      const part = data.subarray(index * CHUNK_SIZE, (index + 1) * CHUNK_SIZE);
      this.#send({ chunk: { id: clip.id, index, payload: this.#keys!.sealChunk(clip, index, part) } });
    }
  }

  #add(clip: Clip) {
    if (clip.data) clip.url = URL.createObjectURL(new Blob([clip.data], { type: clip.type === "image" ? "image/png" : "" }));
    this.#save([clip, ...this.#stored()]);
  }

  /** The stored clips, which another tab may have changed, with what only this one has in memory. */
  #stored(): Clip[] {
    const mine = new Map(this.clips.map((c) => [c.id, c]));
    return loadClips().map((c) => ({ ...mine.get(c.id), ...c, pending: c.pending }));
  }

  #save(clips: Clip[]) {
    this.#show(clips);
    saveClips(this.clips);
  }

  #show(clips: Clip[]) {
    const before = [...this.clips, ...clips];
    this.clips = clips
      .filter((c, i) => clips.findIndex((x) => x.id === c.id) === i)
      .sort((a, b) => b.clock - a.clock)
      .slice(0, MAX_CLIPS);
    let media = 0;
    this.clips = this.clips.map((c) => (c.data && !c.pending && ++media > MAX_MEDIA ? { ...c, data: undefined, url: undefined } : c));
    const inUse = new Set(this.clips.map((c) => c.url));
    for (const { url } of before) if (url && !inUse.has(url)) URL.revokeObjectURL(url);
    this.#changed();
  }

  clear() {
    this.#save([]);
  }
}

/** What to encrypt for a clip, unless it is no longer in memory. */
function plaintext({ type, text, data }: Clip): Bytes | undefined {
  if (type === "text") return text === undefined ? undefined : fromText(text);
  return type === "file" && data ? join([fromText(text + "\0"), data]) : data;
}

function join(parts: Bytes[]): Bytes {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}

/** Decrypts, or returns nothing if the message isn't genuine. */
function attempt<T>(open: () => T): T | undefined {
  try {
    return open();
  } catch (err) {
    console.warn("ignoring a message:", err);
  }
}
