import React, { useEffect, useMemo, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { QRCodeSVG } from 'qrcode.react';
import {
  Activity,
  Camera,
  CircleDot,
  Copy,
  Image,
  Monitor,
  Play,
  QrCode,
  RefreshCw,
  Smartphone,
  Trash2,
  Video,
  WifiOff,
} from 'lucide-react';
import './styles.css';

const API = '';
const CAMERA_KEY = 'petwatch.camera';

function api(path, options = {}) {
  return fetch(`${API}${path}`, {
    headers: options.body instanceof FormData ? options.headers : { 'Content-Type': 'application/json', ...(options.headers || {}) },
    ...options,
  }).then(async (res) => {
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new Error(body.error || res.statusText);
    }
    return res.json();
  });
}

function authHeaders(camera) {
  return { Authorization: `Bearer ${camera.token}` };
}

function App() {
  const path = window.location.pathname;
  if (path.startsWith('/camera/pair/')) return <PairCamera token={path.split('/').pop()} />;
  if (path.startsWith('/camera')) return <CameraApp />;
  return <Dashboard />;
}

function Dashboard() {
  const [cameras, setCameras] = useState([]);
  const [events, setEvents] = useState([]);
  const [pairing, setPairing] = useState(null);
  const [selectedId, setSelectedId] = useState(null);
  const [error, setError] = useState('');

  const selected = cameras.find((c) => c.id === selectedId) || cameras[0];
  const lastEvent = events[0];
  const noRecentActivity = lastEvent && Date.now() - new Date(lastEvent.createdAt).getTime() > 1000 * 60 * 60 * 3;

  async function refresh() {
    try {
      const [nextCameras, nextEvents] = await Promise.all([
        api('/api/cameras'),
        api(selected ? `/api/events?cameraId=${selected.id}` : '/api/events'),
      ]);
      setCameras(nextCameras);
      setEvents(nextEvents);
      if (!selectedId && nextCameras[0]) setSelectedId(nextCameras[0].id);
      setError('');
    } catch (err) {
      setError(err.message);
    }
  }

  async function removeCamera(camera) {
    if (!window.confirm(`Remove ${camera.name}? This deletes its events and snapshots.`)) return;
    try {
      const res = await fetch(`${API}/api/cameras/${camera.id}`, { method: 'DELETE' });
      if (!res.ok && res.status !== 204) {
        const body = await res.json().catch(() => ({}));
        throw new Error(body.error || res.statusText);
      }
      setCameras((prev) => prev.filter((c) => c.id !== camera.id));
      if (selectedId === camera.id) setSelectedId(null);
      refresh();
    } catch (err) {
      setError(err.message);
    }
  }

  async function createPairingToken() {
    try {
      const token = await api('/api/pairing-tokens', { method: 'POST', body: '{}' });
      setPairing(token);
    } catch (err) {
      setError(err.message);
    }
  }

  useEffect(() => {
    refresh();
    const id = setInterval(refresh, 5000);
    return () => clearInterval(id);
  }, [selectedId]);

  return (
    <main className="shell">
      <header className="topbar">
        <div>
          <p className="eyebrow">PetWatch Home Hub</p>
          <h1>Know what your pet did today.</h1>
        </div>
        <button className="primary" onClick={createPairingToken}>
          <QrCode size={18} /> Pair phone
        </button>
      </header>

      {error && <div className="alert danger">{error}</div>}
      {pairing && <PairingPanel pairing={pairing} />}

      <section className="grid">
        <aside className="panel">
          <div className="panelTitle">
            <Smartphone size={18} /> Cameras
          </div>
          <div className="cameraList">
            {cameras.length === 0 && <p className="muted">No phone camera paired yet.</p>}
            {cameras.map((camera) => (
              <div
                key={camera.id}
                className={`cameraRow ${selected?.id === camera.id ? 'active' : ''}`}
              >
                <button className="cameraRowSelect" onClick={() => setSelectedId(camera.id)}>
                  <span className={camera.online ? 'status online' : 'status offline'} />
                  <span>
                    <strong>{camera.name}</strong>
                    <small>{camera.online ? 'Online' : 'Offline'} · last seen {formatTime(camera.lastSeen)}</small>
                  </span>
                </button>
                <button
                  className="cameraRemove"
                  title="Remove camera"
                  aria-label={`Remove ${camera.name}`}
                  onClick={() => removeCamera(camera)}
                >
                  <Trash2 size={16} />
                </button>
              </div>
            ))}
          </div>

          <div className="alerts">
            <div className="panelTitle">
              <CircleDot size={18} /> Alerts
            </div>
            {selected && !selected.online && (
              <div className="alert">
                <WifiOff size={16} /> Camera connection lost.
              </div>
            )}
            {noRecentActivity && (
              <div className="alert">
                <Activity size={16} /> No activity in the last 3 hours.
              </div>
            )}
            {(!selected || (selected.online && !noRecentActivity)) && <p className="muted">No active alerts.</p>}
          </div>
        </aside>

        <section className="mainColumn">
          <LiveView camera={selected} />
          <Timeline events={events} onRefresh={refresh} />
        </section>
      </section>
    </main>
  );
}

function PairingPanel({ pairing }) {
  const url = new URL(pairing.pairingUrl, window.location.origin).toString();
  return (
    <section className="pairing">
      <div>
        <div className="panelTitle">
          <QrCode size={18} /> Pair a camera phone
        </div>
        <p>Open this URL on the old phone, or scan the QR code from the phone camera.</p>
        <code>{url}</code>
        <button className="secondary" onClick={() => navigator.clipboard?.writeText(url)}>
          <Copy size={16} /> Copy URL
        </button>
      </div>
      <div className="qrBox" aria-label="Pairing QR code">
        <QRCodeSVG value={url} size={180} />
      </div>
    </section>
  );
}

function LiveView({ camera }) {
  const videoRef = useRef(null);
  const pcRef = useRef(null);
  const wsRef = useRef(null);
  const [state, setState] = useState('idle');

  async function start() {
    if (!camera) return;
    setState('connecting');
    const pc = new RTCPeerConnection({ iceServers: [] });
    const ws = new WebSocket(wsURL(`/ws/signaling?role=viewer&cameraId=${camera.id}`));
    pcRef.current = pc;
    wsRef.current = ws;

    pc.ontrack = (event) => {
      if (videoRef.current) {
        videoRef.current.srcObject = event.streams[0];
        setState('live');
      }
    };
    pc.onicecandidate = (event) => {
      if (event.candidate) ws.send(JSON.stringify({ type: 'ice-candidate', payload: event.candidate }));
    };
    ws.onmessage = async (event) => {
      const msg = JSON.parse(event.data);
      if (msg.type === 'ready') {
        pc.addTransceiver('video', { direction: 'recvonly' });
        const offer = await pc.createOffer();
        await pc.setLocalDescription(offer);
        ws.send(JSON.stringify({ type: 'offer', payload: offer }));
      }
      if (msg.type === 'answer') await pc.setRemoteDescription(msg.payload);
      if (msg.type === 'ice-candidate') await pc.addIceCandidate(msg.payload).catch(() => {});
    };
    ws.onclose = () => setState((current) => (current === 'live' ? 'ended' : 'offline'));
  }

  function stop() {
    wsRef.current?.close();
    pcRef.current?.close();
    if (videoRef.current) videoRef.current.srcObject = null;
    setState('idle');
  }

  useEffect(() => stop, []);

  return (
    <section className="live">
      <div className="sectionHeader">
        <div className="panelTitle">
          <Monitor size={18} /> Live View
        </div>
        <div className="actions">
          <button className="secondary" disabled={!camera || state === 'connecting' || state === 'live'} onClick={start}>
            <Play size={16} /> Start
          </button>
          <button className="secondary" onClick={stop}>Stop</button>
        </div>
      </div>
      <div className="videoFrame">
        <video ref={videoRef} autoPlay playsInline />
        {state !== 'live' && (
          <div className="videoPlaceholder">
            <Video size={32} />
            <span>{camera ? `Ready for ${camera.name}` : 'Pair a camera to start live view'}</span>
            <small>{state}</small>
          </div>
        )}
      </div>
    </section>
  );
}

function Timeline({ events, onRefresh }) {
  return (
    <section className="panel">
      <div className="sectionHeader">
        <div className="panelTitle">
          <Activity size={18} /> Motion Timeline
        </div>
        <button className="iconButton" title="Refresh timeline" onClick={onRefresh}>
          <RefreshCw size={17} />
        </button>
      </div>
      <div className="timeline">
        {events.length === 0 && <p className="muted">Motion events will appear here.</p>}
        {events.map((event) => (
          <article className="event" key={event.id}>
            <div className="eventIcon">
              <Image size={18} />
            </div>
            <div>
              <strong>{event.type}</strong>
              <p>{event.message || `Motion score ${Math.round(event.score)}`}</p>
              <small>{formatTime(event.createdAt)}</small>
            </div>
            {event.snapshotUrl && <img src={event.snapshotUrl} alt="Motion snapshot" />}
          </article>
        ))}
      </div>
    </section>
  );
}

function PairCamera({ token }) {
  const [name, setName] = useState('Living Room Camera');
  const [error, setError] = useState('');

  async function pair() {
    try {
      const camera = await api('/api/cameras/pair', {
        method: 'POST',
        body: JSON.stringify({ token, name }),
      });
      localStorage.setItem(CAMERA_KEY, JSON.stringify(camera));
      window.location.href = '/camera';
    } catch (err) {
      setError(err.message);
    }
  }

  return (
    <main className="cameraSetup">
      <section className="setupPanel">
        <Camera size={34} />
        <h1>Pair this phone</h1>
        <input value={name} onChange={(event) => setName(event.target.value)} />
        {error && <div className="alert danger">{error}</div>}
        <button className="primary wide" onClick={pair}>Pair camera</button>
      </section>
    </main>
  );
}

function CameraApp() {
  const stored = useMemo(() => {
    try {
      return JSON.parse(localStorage.getItem(CAMERA_KEY) || 'null');
    } catch {
      return null;
    }
  }, []);
  const [camera] = useState(stored);
  const [status, setStatus] = useState('idle');
  const videoRef = useRef(null);
  const canvasRef = useRef(null);
  const streamRef = useRef(null);
  const lastFrameRef = useRef(null);
  const lastEventRef = useRef(0);
  const pcRef = useRef(null);
  const wsRef = useRef(null);
  const wakeLockRef = useRef(null);

  async function requestWakeLock() {
    if (!('wakeLock' in navigator)) return;
    try {
      wakeLockRef.current = await navigator.wakeLock.request('screen');
      wakeLockRef.current.addEventListener('release', () => {
        wakeLockRef.current = null;
      });
    } catch {
      // user denied, low battery, or unsupported — camera still runs while screen on
    }
  }

  async function startCamera() {
    if (!camera) return;
    setStatus('starting');
    const stream = await navigator.mediaDevices.getUserMedia({
      video: {
        facingMode: 'environment',
        width: { ideal: 1920 },
        height: { ideal: 1080 },
        frameRate: { ideal: 30 },
      },
      audio: false,
    });
    streamRef.current = stream;
    videoRef.current.srcObject = stream;
    setStatus('watching');
    await requestWakeLock();
    connectSignaling(stream);
  }

  async function stopCamera() {
    await wakeLockRef.current?.release().catch(() => {});
    wakeLockRef.current = null;
    wsRef.current?.close();
    wsRef.current = null;
    pcRef.current?.close();
    pcRef.current = null;
    streamRef.current?.getTracks().forEach((track) => track.stop());
    streamRef.current = null;
    if (videoRef.current) videoRef.current.srcObject = null;
    lastFrameRef.current = null;
    setStatus('idle');
  }

  function connectSignaling(stream) {
    const ws = new WebSocket(wsURL(`/ws/signaling?role=camera&cameraId=${camera.id}`));
    wsRef.current = ws;
    ws.onmessage = async (event) => {
      const msg = JSON.parse(event.data);
      if (msg.type === 'offer') {
        pcRef.current?.close();
        const pc = new RTCPeerConnection({ iceServers: [] });
        pcRef.current = pc;
        stream.getTracks().forEach((track) => {
          const sender = pc.addTrack(track, stream);
          if (track.kind === 'video') {
            const params = sender.getParameters();
            if (!params.encodings || params.encodings.length === 0) params.encodings = [{}];
            params.encodings[0].maxBitrate = 4_000_000;
            params.encodings[0].maxFramerate = 30;
            sender.setParameters(params).catch(() => {});
          }
        });
        pc.onicecandidate = (iceEvent) => {
          if (iceEvent.candidate) ws.send(JSON.stringify({ type: 'ice-candidate', payload: iceEvent.candidate }));
        };
        await pc.setRemoteDescription(msg.payload);
        const answer = await pc.createAnswer();
        await pc.setLocalDescription(answer);
        ws.send(JSON.stringify({ type: 'answer', payload: answer }));
      }
      if (msg.type === 'ice-candidate') await pcRef.current?.addIceCandidate(msg.payload).catch(() => {});
    };
    ws.onclose = () => setTimeout(() => streamRef.current && connectSignaling(stream), 1500);
  }

  async function heartbeat() {
    if (!camera) return;
    await api(`/api/cameras/${camera.id}/heartbeat`, {
      method: 'POST',
      headers: authHeaders(camera),
      body: '{}',
    }).catch(() => {});
  }

  async function detectMotion() {
    const video = videoRef.current;
    const canvas = canvasRef.current;
    if (!video || !canvas || video.readyState < 2 || !camera) return;
    const width = 160;
    const height = Math.max(90, Math.round((video.videoHeight / video.videoWidth) * width) || 90);
    canvas.width = width;
    canvas.height = height;
    const ctx = canvas.getContext('2d', { willReadFrequently: true });
    ctx.drawImage(video, 0, 0, width, height);
    const current = ctx.getImageData(0, 0, width, height);
    const previous = lastFrameRef.current;
    lastFrameRef.current = current;
    if (!previous) return;

    let changed = 0;
    for (let i = 0; i < current.data.length; i += 16) {
      const diff =
        Math.abs(current.data[i] - previous.data[i]) +
        Math.abs(current.data[i + 1] - previous.data[i + 1]) +
        Math.abs(current.data[i + 2] - previous.data[i + 2]);
      if (diff > 60) changed++;
    }
    const score = (changed / (current.data.length / 16)) * 100;
    const now = Date.now();
    if (score > 7 && now - lastEventRef.current > 20000) {
      lastEventRef.current = now;
      await uploadMotionEvent(camera, video, score);
    }
  }

  useEffect(() => {
    if (!camera) return;
    const heartbeatID = setInterval(heartbeat, 8000);
    const motionID = setInterval(detectMotion, 1200);
    heartbeat();
    const onVisible = () => {
      if (document.visibilityState === 'visible' && streamRef.current && !wakeLockRef.current) {
        requestWakeLock();
      }
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      clearInterval(heartbeatID);
      clearInterval(motionID);
      document.removeEventListener('visibilitychange', onVisible);
      wakeLockRef.current?.release().catch(() => {});
      wakeLockRef.current = null;
      wsRef.current?.close();
      pcRef.current?.close();
      streamRef.current?.getTracks().forEach((track) => track.stop());
    };
  }, [camera]);

  if (!camera) {
    return (
      <main className="cameraSetup">
        <section className="setupPanel">
          <Smartphone size={34} />
          <h1>No camera paired</h1>
          <p className="muted">Create a pairing QR from the dashboard first.</p>
        </section>
      </main>
    );
  }

  return (
    <main className="cameraMode">
      <header>
        <strong>{camera.name}</strong>
        <span>{status}</span>
      </header>
      <video ref={videoRef} autoPlay playsInline muted />
      <canvas ref={canvasRef} hidden />
      {status !== 'watching' ? (
        <button className="primary cameraStart" onClick={startCamera}>
          <Camera size={18} /> Start PetWatch camera
        </button>
      ) : (
        <button className="danger cameraStart" onClick={stopCamera}>
          <Camera size={18} /> Stop camera
        </button>
      )}
    </main>
  );
}

async function uploadMotionEvent(camera, video, score) {
  const canvas = document.createElement('canvas');
  canvas.width = video.videoWidth || 1280;
  canvas.height = video.videoHeight || 720;
  canvas.getContext('2d').drawImage(video, 0, 0, canvas.width, canvas.height);
  const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.78));
  const body = new FormData();
  body.append('type', 'motion');
  body.append('score', String(score));
  body.append('message', 'Motion detected near the pet area.');
  if (blob) body.append('snapshot', blob, 'motion.jpg');
  await api(`/api/cameras/${camera.id}/events`, {
    method: 'POST',
    headers: authHeaders(camera),
    body,
  }).catch(() => {});
}

function wsURL(path) {
  const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${protocol}//${window.location.host}${path}`;
}

function formatTime(value) {
  if (!value) return 'never';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return 'unknown';
  return new Intl.DateTimeFormat(undefined, {
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(date);
}

createRoot(document.getElementById('root')).render(<App />);
