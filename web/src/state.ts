// What this phone remembers, in localStorage. Another tab may be using it at
// the same time, so nothing here is cached.
import { newPrivateKey, randomId } from "./crypto.ts";
import { decode, encode, type Bytes, type Device, type Group, type Header } from "./protocol.ts";

const STATE = "clipsync:v2";
const CLIPS = "clipsync:v2:clips";

export interface State {
  id: string;
  name: string;
  priv: Bytes;
  group?: Group;
  clock: number; // highest Lamport time seen
  // The last relay message processed; see protocol.Hello in Go.
  gen: string;
  seq: number;
}

export interface Clip extends Header {
  text?: string; // the text, or the name of a file
  data?: Bytes; // the image or the file's contents, only in memory
  url?: string; // of data
  pending?: boolean; // the relay doesn't have it yet
}

export function load(): State {
  const saved = localStorage.getItem(STATE);
  if (saved) return decode(saved);
  const state: State = { id: randomId(), name: deviceName(), priv: newPrivateKey(), clock: 0, gen: "", seq: 0 };
  localStorage.setItem(STATE, encode(state));
  return state;
}

export function update(change: (s: State) => void): State {
  const state = load();
  change(state);
  localStorage.setItem(STATE, encode(state));
  return state;
}

function deviceName(): string {
  return /iPhone|iPad|Android/.exec(navigator.userAgent)?.[0] ?? "Browser";
}

/** Replaces this phone's group. */
export function setGroup(group: Group, clock = group.clock) {
  update((s) => Object.assign(s, { group, clock }));
}

export function addDevices(group: Group, devices: Device[]) {
  for (const d of devices) {
    const i = group.devices.findIndex((x) => x.id === d.id);
    if (i < 0) group.devices.push(d);
    else if (Date.parse(d.added) > Date.parse(group.devices[i].added)) group.devices[i] = d;
  }
}

// localStorage holds about 5 million characters, so long texts live only in
// memory, like images and files.
const MAX_STORED_TEXT = 10_000;

export function loadClips(): Clip[] {
  return JSON.parse(localStorage.getItem(CLIPS) ?? "[]");
}

export function saveClips(clips: Clip[]) {
  const stored = clips.map(({ data, url, text, ...c }) => ({ ...c, text: text && text.length <= MAX_STORED_TEXT ? text : undefined }));
  localStorage.setItem(CLIPS, JSON.stringify(stored));
}

/** Calls back when another tab changed something. */
export function onStored(state: () => void, clips: () => void) {
  addEventListener("storage", (e) => {
    if (e.key === STATE) state();
    if (e.key === CLIPS) clips();
  });
}

export const isForgotten = () => localStorage.getItem(STATE) === null;

export function forget() {
  localStorage.removeItem(STATE);
  localStorage.removeItem(CLIPS);
}
