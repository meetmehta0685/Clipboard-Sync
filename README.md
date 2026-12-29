<img src="web/public/icon.svg" width="64" height="64" alt="">

# ClipSync

Copy on one device and it appears on your others in about a second: text, images and small files. Computers on the same network talk directly. Everything else goes through a relay you run yourself. Clips are end-to-end encrypted, so the relay can't read them.

```
 Laptop (macOS)          Desktop (Windows/Linux)        Phone (web app)
 ┌──────────┐             ┌──────────┐                  ┌──────────┐
 │clipsyncd │◀── LAN ───▶│clipsyncd │                  │ ClipSync │
 └────┬─────┘             └────┬─────┘                  └────┬─────┘
      └────────────────────────┼─────────────────────────────┘
                          ┌────┴────┐
                          │  relay  │  sees only ciphertext
                          └─────────┘
```

**Phones need a tap.** iOS and Android don't let apps read the clipboard in the background. On the phone, tap **Send clipboard**, or on Android use **Share → ClipSync**. Clips from your computers appear while the app is open; tap one to copy it.

## Quick start

You need Go 1.27, and Node 24 with pnpm for the phone app.

```sh
make up        # build, then start the relay, the daemon and (on macOS) the menu bar app
make status    # what is running
make logs      # follow the logs
make down      # stop everything
```

Other devices must be able to reach the relay, so give the daemon an address that works for all of them:

```sh
bin/clipsyncd config relay http://192.168.1.20:8787   # or https://your-host
```

Then add a device with `bin/clipsyncd pair`. Scan the QR code with a phone, or run the command it prints on another computer. On an iPhone, add ClipSync to the Home Screen first and paste the link there, because the installed app can't see what you paired in Safari.

**The phone app needs HTTPS** to use the clipboard, to be installed and to appear in the share sheet. Put the relay behind something that handles TLS (Caddy, `tailscale serve`, a hosting service) or start it with `-tls-cert` and `-tls-key`.

To run only the relay somewhere:

```sh
docker build -t clipsync-relay .
docker run -p 8787:8787 clipsync-relay
```

## Using it

`bin/clipsyncd` without arguments lists all commands. Some of them:

```
clipsyncd history invoice    find a recent clip
clipsyncd copy 2751306f      put it back on the clipboard
clipsyncd send file.pdf      send a file; it lands in ~/Downloads/ClipSync
clipsyncd pause              stop sending what you copy
clipsyncd remove iphone      remove a device and change the group's key
clipsyncd config             show the settings
```

Copying these doesn't send them: anything a password manager marks as concealed, and text that looks like a private key, an API token or a card number (turn that off with `config filter_secrets false`).

## How it works

Every clip is announced on every path, LAN and relay, and receivers drop duplicates. There is no path to choose and nothing to fail over.

- **Ordering.** Clips carry a hybrid logical clock: the time, but always later than any clip the device has seen. The latest wins on every device, so clipboards converge however messages are delayed or reordered, even if a device's time is wrong.
- **Large clips** are cut into 256 KiB chunks, and text overtakes them. A sender announces a clip with its first chunk, and receivers ask for the others.
- **Offline devices.** The relay keeps each group's latest messages in memory and numbers them. A device resumes after the last number it saw. A computer repeats the last 16 clips it sent until the relay has them, unless its daemon restarts first.
- **Echoes.** The daemon remembers what it wrote to the clipboard and doesn't take it for a copy.

### Security

| | |
|---|---|
| Keys | Each device has an X25519 key pair. A group shares one random key, and everything else is derived from it with HKDF. Computers keep both in the OS keychain, or in a file only you can read where there is none. The phone keeps them in the browser's storage. |
| Clips | XChaCha20-Poly1305. The header is authenticated with every chunk, so the relay can't alter it or move chunks around. |
| What the relay sees | A room name derived from the group key, IP addresses, and each clip's time, type, size and sending device ID. |
| Pairing | The link holds the inviter's public key and a one-time code, in the part of the URL that browsers don't send. The new device introduces itself encrypted with the code and gets the group key sealed to its own public key. |
| LAN | Noise IK with the same device keys. Only members with the current group key can connect. |
| Removing a device | The others get a new group key, each sealed to its own public key and tied to the key it replaces. |
| History | A SQLite database on each computer, with encrypted contents. |

Whoever runs the relay also serves the phone app, so a malicious relay could serve one that leaks keys. Run your own.

## Development

```sh
make test             # Go and web tests
make demo             # two devices and a relay on this machine sync a clip
cd web && pnpm dev    # the phone app with live reload, using the relay on port 8787
```

To run several daemons on one machine, give each its own profile and a file as its clipboard:

```sh
clipsyncd -home /tmp/a -file-keystore -clipboard-file /tmp/a.txt run
```

| | |
|---|---|
| `cmd/clipsyncd` | the daemon and its command line |
| `cmd/clipsync-tray` | the menu bar app |
| `cmd/relay`, `internal/hub` | the relay |
| `internal/engine` | sync itself |
| `internal/daemon` | wires everything up and serves the local API |
| `internal/transport` | connections over LAN and relay |
| `internal/protocol`, `internal/crypto` | messages and encryption |
| `internal/pairing` | adding devices |
| `internal/config`, `internal/keystore`, `internal/store` | settings, secrets and history |
| `internal/clipboard` | the system clipboard |
| `web` | the phone app |

## Known limits

- Clips are limited to 25 MB. Files you copy in a file manager aren't synced; use `clipsyncd send`.
- The relay keeps at most 50 messages and 64 MiB per group, in memory. A device that was offline for longer misses the rest, including a key change; pair it again.
- If two devices each remove a device at the same moment, the group splits. Pair them again.
- On Linux and Windows the clipboard and tray code is only compiled in CI. It hasn't been used on a real desktop.
