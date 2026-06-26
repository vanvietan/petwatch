# PetWatch

PetWatch turns an old phone into a LAN-first pet camera. The phone runs a PWA camera, streams live video to the dashboard over WebRTC, detects motion locally, and uploads timeline snapshots to a Go home hub.

## How it works

```
   Old phone (PWA camera)                Dashboard (React PWA)
   - getUserMedia capture                - live video viewer
   - canvas frame-diff motion            - camera list + alerts
   - uploads JPEG snapshots              - motion timeline
            \                                   /
             \---- WebRTC media (peer-to-peer) ----/
              \                                 /
               \-- WS signaling (SDP/ICE relay) --/
                            |
                   Go hub  :8080
                   - REST API (pairing, cameras, events, snapshots)
                   - /ws/signaling WebRTC relay
                   - serves built dist/ frontend
                   - SQLite metadata (data/petwatch.db)
                   - snapshot files (data/snapshots/)
```

Flow:

1. **Pair** — dashboard calls `POST /api/pairing-tokens`, renders a one-time QR. Phone scans, calls `POST /api/cameras/pair` with the token, gets a camera token.
2. **Live view** — phone and dashboard both connect to `/ws/signaling`. Hub relays SDP/ICE between them. Video flows **peer-to-peer over WebRTC**, not through the hub.
3. **Motion** — phone diffs canvas frames locally. On motion it `POST /api/cameras/{id}/events` with a JPEG snapshot. Hub stores file on disk + row in SQLite.
4. **Timeline + alerts** — dashboard polls `GET /api/events` and `GET /api/cameras`. Heartbeats (`POST /api/cameras/{id}/heartbeat`) drive offline / no-activity alerts.

The Go hub serves the built frontend (`dist/`) at `/`, so in production one process serves both UI and API on `:8080`.

### Layout

| Path | Role |
|------|------|
| `cmd/petwatch/main.go` | Go hub: REST API, WS signaling, static serve, SQLite |
| `src/main.jsx` | React PWA: dashboard + phone camera |
| `index.html`, `vite.config.js` | Vite frontend entry + dev proxy to `:8080` |
| `data/` | runtime: `petwatch.db` + `snapshots/` |

### Env

| Var | Default | Use |
|-----|---------|-----|
| `PETWATCH_DATA_DIR` | `data` | SQLite + snapshot storage dir |
| `PETWATCH_RETENTION_DAYS` | `14` | Days to keep events/snapshots; older pruned hourly. `0` = keep forever |
| `PETWATCH_ADDR` | `:8080` | listen address |
| `PETWATCH_TLS_CERT` | _(off)_ | TLS cert path; set with key to serve HTTPS |
| `PETWATCH_TLS_KEY` | _(off)_ | TLS key path |

## Run — one command

Build frontend, then start the hub (serves UI + API on one port):

```bash
npm install && npm run build && npm run server
```

Open: `http://localhost:8080/dashboard`

For phone testing, open the dashboard from a LAN IP/hostname (same Wi-Fi), make a pairing QR, scan with the old phone.

## Phone camera over LAN (HTTPS required)

Browsers block `getUserMedia` (camera) on plain HTTP except `localhost`. To pair a real phone over LAN, serve the hub over HTTPS.

**Prefer the machine's mDNS hostname (e.g. `annvv.local`) over a raw IP.** The hostname follows the machine across networks; the LAN IP changes when you move between home and office, which breaks a cert (and QR) baked to a fixed IP. Find your hostname with `hostname` (macOS Bonjour broadcasts `*.local` automatically).

1. Generate a self-signed cert. Use your hostname as the primary name, with IPs as fallback (replace `annvv.local` / `172.16.10.45`):

   ```bash
   mkdir -p certs && openssl req -x509 -newkey rsa:2048 -nodes \
     -keyout certs/key.pem -out certs/cert.pem -days 825 \
     -subj "/CN=annvv.local" \
     -addext "subjectAltName=DNS:annvv.local,IP:172.16.10.45,IP:127.0.0.1,DNS:localhost"
   ```

   If your home router assigns the Mac a fixed IP (DHCP reservation), add that IP to the SAN list too — then the cert stays valid whether you reach the hub by hostname or IP.

2. Build + run with TLS:

   ```bash
   npm run build && npm run server:tls
   ```

3. On the computer open `https://annvv.local:8080/dashboard`, accept the self-signed cert warning, make a QR.
4. On the phone scan it, accept the same cert warning. Camera now works (secure context).

Because the cert and QR use the hostname, the same setup works at home and at the office with no regeneration — the LAN IP can change underneath it.

The cert is self-signed, so both devices show a one-time "not private" warning — proceed past it. `pairingUrl` and WebSocket signaling inherit the page origin, so HTTPS → WSS automatically.

**Requirements / gotchas:**

- Phone and Mac must be on the **same Wi-Fi**. iOS resolves `*.local` natively; Android 12+ does too, older Android may not — fall back to a fixed IP there.
- Keep the Mac awake — the mDNS responder must stay alive for `annvv.local` to resolve.
- Some office Wi-Fi enables **client isolation**, blocking device-to-device traffic even with a valid cert. Test at home first.

## Remote viewing over Tailscale (anywhere, real cert)

Tailscale puts every device on one private network (a *tailnet*), so the phone and the dashboard talk as if on the same LAN — from anywhere, no port forwarding, no STUN/TURN. It also issues a **real Let's Encrypt cert** for the machine's `*.ts.net` name, so there's no self-signed "not private" warning.

One-time setup:

1. Install + start Tailscale on the Mac (hub) and on every viewing device / phone, all signed into the **same tailnet**.

   ```bash
   tailscale up
   ```

2. In the Tailscale admin console enable **MagicDNS** and **HTTPS certificates** (DNS tab).

3. Issue the cert and start the hub with it:

   ```bash
   npm run build
   npm run ts:cert      # writes certs/ts.crt + certs/ts.key for this machine's *.ts.net name
   npm run server:ts
   ```

4. Open `https://<machine>.<tailnet>.ts.net:8080/dashboard` from any device on the tailnet, make a QR, scan with the phone.

Why this works with no code change: `pairingUrl` and WebSocket signaling inherit the page origin, so the QR and WSS automatically use the `.ts.net` host. The `.ts.net` name and cert are stable across networks — same setup works at home, office, or cellular.

Renew the cert (Tailscale certs are short-lived) by re-running `npm run ts:cert` before expiry.

## Run — dev (two terminals, hot reload)

```bash
npm run server   # Go hub on :8080
npm run dev      # Vite on :5173 (proxies /api, /ws, /snapshots to :8080)
```

Open: `http://localhost:5173/dashboard`

## Deferred from V1

- Two-way audio.
- Manual / event video clip recording.
- YOLO / Apple Vision pet detection and daily recap.
- Cloud accounts and multi-tenant auth.
