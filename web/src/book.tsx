import { ClipboardPaste, FileDown, Paperclip, SendHorizontal, Type } from "lucide-react";
import { useEffect, useReducer, useRef, useState } from "react";

import { toPng } from "./image.ts";
import { load, type Clip } from "./state.ts";
import type { Sync } from "./sync.ts";

// Browsers offer the clipboard only over https.
const canCopy = window.isSecureContext && !!navigator.clipboard;

/** The list of clips, and the bar to send one. */
export function Book({ sync }: { sync: Sync }) {
  const [composing, setComposing] = useState(false);
  const [draft, setDraft] = useState("");
  const [stamp, setStamp] = useState<{ id: string; label: string }>();
  const [problem, setProblem] = useState("");
  const [, refreshAges] = useReducer((n: number) => n + 1, 0);
  const openedAt = useRef(Date.now());
  const fileInput = useRef<HTMLInputElement>(null);
  const { id, group } = load();

  useEffect(() => {
    const timer = setInterval(refreshAges, 30_000);
    return () => clearInterval(timer);
  }, []);

  useEffect(() => {
    const timer = setTimeout(() => setStamp(undefined), 1600);
    return () => clearTimeout(timer);
  }, [stamp]);

  /** Runs what a button does and shows what goes wrong. */
  async function attempt(action: () => Promise<void>) {
    setProblem("");
    try {
      await action();
    } catch (err) {
      setProblem((err as Error).message);
    }
  }

  async function send(type: Clip["type"], content: { text?: string; data?: Clip["data"] }) {
    setStamp({ id: await sync.publish(type, content), label: "SENT" });
  }

  async function sendClipboard() {
    if (!canCopy) return setComposing(true);
    let items: ClipboardItem[];
    try {
      items = await navigator.clipboard.read();
    } catch {
      setComposing(true);
      throw new Error("ClipSync wasn’t allowed to read the clipboard. Paste into the box instead.");
    }
    for (const item of items) {
      const image = item.types.find((t) => t.startsWith("image/"));
      if (image) return send("image", { data: await toPng(await item.getType(image)) });
      if (item.types.includes("text/plain")) {
        const text = await (await item.getType("text/plain")).text();
        if (text.trim()) return send("text", { text });
      }
    }
    throw new Error("There is no text or image on the clipboard.");
  }

  async function sendFile(file: File) {
    const png = file.type.startsWith("image/") && (await toPng(file).catch(() => undefined)); // not every browser knows every format
    if (png) return send("image", { data: png });
    return send("file", { text: file.name, data: new Uint8Array(await file.arrayBuffer()) });
  }

  async function copy(clip: Clip) {
    try {
      if (clip.type === "image") await navigator.clipboard.write([new ClipboardItem({ "image/png": new Blob([clip.data!], { type: "image/png" }) })]);
      else await navigator.clipboard.writeText(clip.text!);
    } catch {
      throw new Error("The browser didn’t allow copying. Long-press the clip to copy it instead.");
    }
    setStamp({ id: clip.id, label: "COPIED" });
  }

  return (
    <>
      {!canCopy && (
        <p className="notice">
          <strong>Clipboard access needs HTTPS.</strong> You can still read and send clips here. To copy and paste with one tap, open ClipSync over an <code>https://</code> address.
        </p>
      )}
      {problem && (
        <p className="notice error" role="alert">
          {problem}
        </p>
      )}
      <p className="sr-only" aria-live="polite">
        {stamp?.label}
      </p>
      {sync.clips.length === 0 && (
        <div className="empty">
          <strong>No clips yet</strong>
          Copy something on your computer and it appears here. Or send this phone’s clipboard with the button below.
        </div>
      )}
      <ol className="leaves" aria-label="Clips, newest first">
        {sync.clips.map((clip) => (
          <Leaf
            key={clip.id}
            clip={clip}
            from={clip.origin === id ? "This phone" : (group?.devices.find((d) => d.id === clip.origin)?.name ?? "Unknown device")}
            isNew={clip.origin !== id && clip.sent > openedAt.current}
            stamp={stamp?.id === clip.id ? stamp.label : undefined}
            onCopy={() => attempt(() => copy(clip))}
          />
        ))}
      </ol>

      <div className="bar">
        {composing && (
          <form
            className="composer"
            onSubmit={(e) => {
              e.preventDefault();
              setDraft("");
              setComposing(false);
              attempt(() => send("text", { text: draft }));
            }}
          >
            <textarea className="input" autoFocus aria-label="Text to send" placeholder="Type or paste text to send" value={draft} onChange={(e) => setDraft(e.target.value)} />
            <button className="btn btn-primary" type="submit" disabled={!draft.trim()}>
              <SendHorizontal size={20} aria-hidden /> Send text
            </button>
          </form>
        )}
        <div className="bar-inner">
          <button type="button" className="btn btn-primary" onClick={() => attempt(sendClipboard)}>
            <ClipboardPaste size={20} aria-hidden /> Send clipboard
          </button>
          <button type="button" className="icon-btn btn" onClick={() => setComposing(!composing)} aria-label="Type text to send" aria-expanded={composing}>
            <Type size={20} />
          </button>
          <button type="button" className="icon-btn btn" onClick={() => fileInput.current!.click()} aria-label="Send a photo or file">
            <Paperclip size={20} />
          </button>
          <input
            ref={fileInput}
            type="file"
            hidden
            onChange={(e) => {
              const file = e.target.files?.[0];
              e.target.value = "";
              if (file) attempt(() => sendFile(file));
            }}
          />
        </div>
      </div>
    </>
  );
}

interface LeafProps {
  clip: Clip;
  from: string;
  isNew: boolean;
  stamp?: string;
  onCopy: () => void;
}

/** One numbered page of the book. The number is the clip's Lamport time. */
function Leaf({ clip, from, isNew, stamp, onCopy }: LeafProps) {
  const { type, text, url } = clip;
  const gone = type === "text" ? text === undefined : !url;
  const body = (
    <>
      <span className="leaf-meta">
        <span className="leaf-no">No. {String(clip.clock).padStart(4, "0")}</span>
        <span>{from}</span>
        <time className="leaf-age">{age(clip.sent)}</time>
      </span>
      {type === "text" && text !== undefined && <span className={/^https?:\/\/\S+$/.test(text.trim()) ? "leaf-text is-link" : "leaf-text"}>{text}</span>}
      {type === "image" && url && <img className="leaf-image" src={url} alt="" />}
      {type === "file" && (
        <span className="leaf-file">
          <FileDown size={22} aria-hidden /> {text}
        </span>
      )}
      {gone && <span className="leaf-hint">This {type} was only kept until you closed the app ({size(clip.size)})</span>}
      {clip.pending && !gone && <span className="leaf-hint">Waiting for the relay…</span>}
    </>
  );
  return (
    <li className={isNew ? "leaf is-new" : "leaf"}>
      {gone || (type !== "file" && !canCopy) ? (
        <div className="leaf-body">{body}</div>
      ) : type === "file" ? (
        <a className="leaf-body" href={url} download={text}>
          {body}
        </a>
      ) : (
        <button type="button" className="leaf-body" onClick={onCopy} aria-label={`Copy ${type === "image" ? "image" : text!.slice(0, 80)} from ${from}`}>
          {body}
        </button>
      )}
      {stamp && (
        <span className="stamp" aria-hidden>
          {stamp}
        </span>
      )}
    </li>
  );
}

function age(sent: number): string {
  const minutes = Math.floor((Date.now() - sent) / 60_000);
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes} min`;
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)} h`;
  return new Date(sent).toLocaleDateString(undefined, { month: "short", day: "numeric" });
}

function size(bytes: number): string {
  return bytes < 1024 * 1024 ? `${Math.ceil(bytes / 1024)} KB` : `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}
