import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { App } from "./app.tsx";
import { load } from "./state.ts";
import "./styles.css";
import { Sync } from "./sync.ts";

if (import.meta.env.PROD) navigator.serviceWorker?.register("./sw.js");

const sync = new Sync();
sync.connect();

// Android's share sheet opens the app with what was shared in the query.
const shared = new URLSearchParams(location.search);
if (shared.size > 0) {
  history.replaceState(null, "", "./");
  const [text = "", url = ""] = [shared.get("text") ?? shared.get("title"), shared.get("url")].map((s) => s?.trim());
  const both = text.includes(url) ? text : `${text}\n${url}`.trim();
  if (both && load().group) sync.publish("text", { text: both });
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App sync={sync} />
  </StrictMode>,
);
