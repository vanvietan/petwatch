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

1. Generate a self-signed cert covering your LAN IP (replace `172.16.10.45`):

   ```bash
   mkdir -p certs && openssl req -x509 -newkey rsa:2048 -nodes \
     -keyout certs/key.pem -out certs/cert.pem -days 825 \
     -subj "/CN=petwatch" \
     -addext "subjectAltName=IP:172.16.10.45,IP:127.0.0.1,DNS:localhost"
   ```

2. Build + run with TLS:

   ```bash
   npm run build && npm run server:tls
   ```

3. On the computer open `https://172.16.10.45:8080/dashboard`, accept the self-signed cert warning, make a QR.
4. On the phone scan it, accept the same cert warning. Camera now works (secure context).

The cert is self-signed, so both devices show a one-time "not private" warning — proceed past it. `pairingUrl` and WebSocket signaling inherit the page origin, so HTTPS → WSS automatically.

## Run — dev (two terminals, hot reload)

```bash
npm run server   # Go hub on :8080
npm run dev      # Vite on :5173 (proxies /api, /ws, /snapshots to :8080)
```

Open: `http://localhost:5173/dashboard`

## Deferred from V1

- Two-way audio.
- Manual / event video clip recording.
- Remote viewing from outside the home.
- YOLO / Apple Vision pet detection and daily recap.
- Cloud accounts and multi-tenant auth.
