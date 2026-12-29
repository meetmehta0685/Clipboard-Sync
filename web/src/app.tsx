import { Settings as SettingsIcon, X } from "lucide-react";
import { useEffect, useState, useSyncExternalStore } from "react";

import { Book } from "./book.tsx";
import { join, parseInvite } from "./pair.ts";
import { forget, load } from "./state.ts";
import type { Status, Sync } from "./sync.ts";

export function App({ sync }: { sync: Sync }) {
  useSyncExternalStore(sync.subscribe, sync.version);
  const [link, setLink] = useState(location.hash);
  const [settings, setSettings] = useState(false);
  useEffect(() => {
    const read = () => setLink(location.hash);
    addEventListener("hashchange", read);
    return () => removeEventListener("hashchange", read);
  }, []);
  const { id, group } = load();

  if (link || !group) {
    const close = () => {
      history.replaceState(null, "", "./"); // it has the one-time code
      setLink("");
    };
    return (
      <div className="book">
        <Masthead />
        {link ? <Pairing key={link} link={link} sync={sync} onClose={close} /> : <Onboarding onLink={setLink} />}
      </div>
    );
  }
  const others = group.devices.filter((d) => d.id !== id).length;
  return (
    <div className="book">
      <Masthead status={sync.status} others={others}>
        <button type="button" className="icon-btn" onClick={() => setSettings(!settings)} aria-label="Settings" aria-expanded={settings}>
          {settings ? <X size={22} /> : <SettingsIcon size={22} />}
        </button>
      </Masthead>
      {settings ? <Settings sync={sync} /> : <Book sync={sync} />}
    </div>
  );
}

const statusText: Record<Status, string> = { online: "Connected", connecting: "Connecting…", offline: "Offline, retrying" };

function Masthead({ status, others, children }: { status?: Status; others?: number; children?: React.ReactNode }) {
  return (
    <header className="masthead">
      <h1 className="wordmark">ClipSync</h1>
      {status && (
        <span className="status" data-state={status} role="status">
          <span className="status-dot" aria-hidden />
          {statusText[status]}
          {status === "online" && ` · ${others} other ${others === 1 ? "device" : "devices"}`}
        </span>
      )}
      {children}
    </header>
  );
}

function Onboarding({ onLink }: { onLink: (link: string) => void }) {
  const [link, setLink] = useState("");
  return (
    <section className="sheet">
      <h1>Pair this phone</h1>
      <p>ClipSync keeps your clipboard in step across your computers and this phone. Everything is encrypted on your devices before it leaves them.</p>
      <ol className="steps">
        <li>
          On your computer, run <code>clipsyncd pair</code>.
        </li>
        <li>Point this phone’s camera at the code it shows and open the link.</li>
      </ol>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          onLink(link);
        }}
      >
        <div className="field">
          <label htmlFor="link">Or paste the pairing link</label>
          <input id="link" className="input" inputMode="url" autoComplete="off" placeholder="https://…/#…" required value={link} onChange={(e) => setLink(e.target.value)} />
        </div>
        <button className="btn btn-primary" type="submit">
          Pair
        </button>
      </form>
      <h2>Why do I tap to send?</h2>
      <p>iOS and Android don’t let any app read the clipboard in the background. Computers sync on their own. On the phone you send with one tap, and new clips from your computers appear here by themselves.</p>
    </section>
  );
}

function Pairing({ link, sync, onClose }: { link: string; sync: Sync; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function pair() {
    setBusy(true);
    setError("");
    try {
      await join(parseInvite(link));
      sync.switchGroup();
      onClose();
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  }

  let name = "";
  let problem = error;
  try {
    name = parseInvite(link).name;
  } catch (err) {
    problem = (err as Error).message;
  }
  return (
    <section className="sheet">
      <h1>{name ? `Pair with ${name}?` : "Pairing didn’t work"}</h1>
      {name && load().group && <p>This phone is already in a group. Joining this one replaces it.</p>}
      {problem && (
        <p className="error" role="alert">
          {problem}
        </p>
      )}
      <div className="row">
        {name && (
          <button type="button" className="btn btn-primary" onClick={pair} disabled={busy}>
            {busy ? "Pairing…" : "Pair"}
          </button>
        )}
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
      </div>
    </section>
  );
}

function Settings({ sync }: { sync: Sync }) {
  const [confirming, setConfirming] = useState(false);
  const { id, group } = load();
  return (
    <section className="sheet">
      <h1>Devices</h1>
      <ul className="devices">
        {group!.devices.map((d) => (
          <li key={d.id}>
            {d.name}
            {d.id === id && " (this phone)"}
          </li>
        ))}
      </ul>
      <p>
        To add a device, run <code>clipsyncd pair</code> on a computer. To remove one, run <code>clipsyncd remove</code>, which changes the group’s key so the device can’t read anything sent afterwards.
      </p>

      <h2>History</h2>
      <p>This phone keeps the last 100 clips. Images, files and very long texts are gone when you close the app.</p>
      <button type="button" className="btn" onClick={() => sync.clear()} disabled={sync.clips.length === 0}>
        Clear history
      </button>

      <div className="danger-zone">
        <h2>Unpair this phone</h2>
        <p>
          This deletes the phone’s keys and history. Then remove the phone from the group with <code>clipsyncd remove</code> on a computer.
        </p>
        {confirming ? (
          <div className="row">
            <button
              type="button"
              className="btn btn-danger"
              onClick={() => {
                forget();
                location.reload();
              }}
            >
              Yes, unpair
            </button>
            <button type="button" className="btn" onClick={() => setConfirming(false)}>
              Keep paired
            </button>
          </div>
        ) : (
          <button type="button" className="btn btn-danger" onClick={() => setConfirming(true)}>
            Unpair this phone…
          </button>
        )}
      </div>
    </section>
  );
}
