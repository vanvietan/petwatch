package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	_ "modernc.org/sqlite"
)

const (
	defaultAddr          = ":8080"
	pairingTokenTTL      = 10 * time.Minute
	cameraOfflineTTL     = 20 * time.Second
	defaultRetentionDays = 14
	janitorInterval      = 1 * time.Hour
)

type app struct {
	db        *sql.DB
	dataDir   string
	snapDir   string
	signaling *signalingHub
}

type camera struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Token     string `json:"-"`
	CreatedAt string `json:"createdAt"`
	LastSeen  string `json:"lastSeen"`
	Online    bool   `json:"online"`
}

type event struct {
	ID          int64   `json:"id"`
	CameraID    int64   `json:"cameraId"`
	Type        string  `json:"type"`
	Score       float64 `json:"score"`
	Message     string  `json:"message"`
	SnapshotID  *int64  `json:"snapshotId,omitempty"`
	SnapshotURL string  `json:"snapshotUrl,omitempty"`
	CreatedAt   string  `json:"createdAt"`
}

type pairingToken struct {
	Token      string `json:"token"`
	PairingURL string `json:"pairingUrl"`
	ExpiresAt  string `json:"expiresAt"`
}

func main() {
	ctx := context.Background()
	dataDir := getenv("PETWATCH_DATA_DIR", "data")
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "petwatch.db"))
	if err != nil {
		log.Fatal(err)
	}
	a := &app{
		db:        db,
		dataDir:   dataDir,
		snapDir:   filepath.Join(dataDir, "snapshots"),
		signaling: newSignalingHub(),
	}
	if err := a.init(ctx); err != nil {
		log.Fatal(err)
	}

	retention := time.Duration(getenvInt("PETWATCH_RETENTION_DAYS", defaultRetentionDays)) * 24 * time.Hour
	go a.runJanitor(ctx, retention)

	mux := http.NewServeMux()
	a.routes(mux)

	addr := getenv("PETWATCH_ADDR", defaultAddr)
	certFile := getenv("PETWATCH_TLS_CERT", "")
	keyFile := getenv("PETWATCH_TLS_KEY", "")
	if certFile != "" && keyFile != "" {
		log.Printf("PetWatch listening on https://localhost%s", addr)
		log.Fatal(http.ListenAndServeTLS(addr, certFile, keyFile, mux))
	}
	log.Printf("PetWatch listening on http://localhost%s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func (a *app) init(ctx context.Context) error {
	if err := os.MkdirAll(a.snapDir, 0o755); err != nil {
		return err
	}
	_, err := a.db.ExecContext(ctx, `
PRAGMA journal_mode = WAL;
CREATE TABLE IF NOT EXISTS cameras (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  token TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL,
  last_seen TEXT
);
CREATE TABLE IF NOT EXISTS pairing_tokens (
  token TEXT PRIMARY KEY,
  expires_at TEXT NOT NULL,
  used_at TEXT
);
CREATE TABLE IF NOT EXISTS snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  camera_id INTEGER NOT NULL REFERENCES cameras(id),
  path TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  camera_id INTEGER NOT NULL REFERENCES cameras(id),
  type TEXT NOT NULL,
  score REAL NOT NULL DEFAULT 0,
  message TEXT NOT NULL DEFAULT '',
  snapshot_id INTEGER REFERENCES snapshots(id),
  created_at TEXT NOT NULL
);
`)
	return err
}

// runJanitor periodically purges expired pairing tokens and snapshots/events
// older than the retention window, keeping disk + DB bounded.
func (a *app) runJanitor(ctx context.Context, retention time.Duration) {
	a.purge(ctx, retention)
	ticker := time.NewTicker(janitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.purge(ctx, retention)
		}
	}
}

func (a *app) purge(ctx context.Context, retention time.Duration) {
	if err := a.purgePairingTokens(ctx); err != nil {
		log.Printf("janitor: purge pairing tokens: %v", err)
	}
	if retention > 0 {
		if err := a.purgeOldSnapshots(ctx, retention); err != nil {
			log.Printf("janitor: purge snapshots: %v", err)
		}
	}
}

// purgePairingTokens drops one-time tokens that are already used or expired.
func (a *app) purgePairingTokens(ctx context.Context) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := a.db.ExecContext(ctx, `DELETE FROM pairing_tokens WHERE used_at IS NOT NULL OR expires_at < ?`, now)
	return err
}

// purgeOldSnapshots deletes events and snapshot rows (and their files on disk)
// older than the retention cutoff.
func (a *app) purgeOldSnapshots(ctx context.Context, retention time.Duration) error {
	cutoff := time.Now().UTC().Add(-retention).Format(time.RFC3339)

	rows, err := a.db.QueryContext(ctx, `SELECT path FROM snapshots WHERE created_at < ?`, cutoff)
	if err != nil {
		return err
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		paths = append(paths, p)
	}
	rows.Close()

	if _, err := a.db.ExecContext(ctx, `DELETE FROM events WHERE created_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM snapshots WHERE created_at < ?`, cutoff); err != nil {
		return err
	}
	for _, p := range paths {
		_ = os.Remove(filepath.Join(a.dataDir, p))
	}
	return nil
}

func (a *app) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/pairing-tokens", a.handleCreatePairingToken)
	mux.HandleFunc("POST /api/cameras/pair", a.handlePairCamera)
	mux.HandleFunc("GET /api/cameras", a.handleListCameras)
	mux.HandleFunc("DELETE /api/cameras/{id}", a.handleDeleteCamera)
	mux.HandleFunc("POST /api/cameras/{id}/heartbeat", a.handleHeartbeat)
	mux.HandleFunc("POST /api/cameras/{id}/events", a.handleCreateEvent)
	mux.HandleFunc("GET /api/events", a.handleListEvents)
	mux.HandleFunc("GET /api/snapshots/{id}", a.handleSnapshot)
	mux.HandleFunc("GET /ws/signaling", a.signaling.handle)
	mux.HandleFunc("/", serveFrontend)
}

func (a *app) handleCreatePairingToken(w http.ResponseWriter, r *http.Request) {
	token := randomToken()
	expires := time.Now().Add(pairingTokenTTL).UTC()
	_, err := a.db.ExecContext(r.Context(), `INSERT INTO pairing_tokens(token, expires_at) VALUES(?, ?)`, token, expires.Format(time.RFC3339))
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, pairingToken{
		Token:      token,
		PairingURL: fmt.Sprintf("/camera/pair/%s", token),
		ExpiresAt:  expires.Format(time.RFC3339),
	}, http.StatusCreated)
}

func (a *app) handlePairCamera(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, err, http.StatusBadRequest)
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	req.Name = strings.TrimSpace(req.Name)
	if req.Token == "" {
		writeError(w, errors.New("token is required"), http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		req.Name = "PetWatch Camera"
	}

	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	var expiresAt string
	var usedAt sql.NullString
	err = tx.QueryRowContext(r.Context(), `SELECT expires_at, used_at FROM pairing_tokens WHERE token = ?`, req.Token).Scan(&expiresAt, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, errors.New("invalid pairing token"), http.StatusUnauthorized)
		return
	}
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	expires, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || time.Now().UTC().After(expires) || usedAt.Valid {
		writeError(w, errors.New("pairing token expired or already used"), http.StatusUnauthorized)
		return
	}

	cameraToken := randomToken()
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(r.Context(), `INSERT INTO cameras(name, token, created_at, last_seen) VALUES(?, ?, ?, ?)`, req.Name, cameraToken, now, now)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(r.Context(), `UPDATE pairing_tokens SET used_at = ? WHERE token = ?`, now, req.Token); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"id":    id,
		"name":  req.Name,
		"token": cameraToken,
	}, http.StatusCreated)
}

func (a *app) handleListCameras(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id, name, token, created_at, COALESCE(last_seen, '') FROM cameras ORDER BY id DESC`)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	cameras := []camera{}
	for rows.Next() {
		var c camera
		if err := rows.Scan(&c.ID, &c.Name, &c.Token, &c.CreatedAt, &c.LastSeen); err != nil {
			writeError(w, err, http.StatusInternalServerError)
			return
		}
		c.Online = isOnline(c.LastSeen)
		cameras = append(cameras, c)
	}
	writeJSON(w, cameras, http.StatusOK)
}

func (a *app) handleDeleteCamera(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}

	// Collect snapshot files before deleting rows so we can clean disk after commit.
	rows, err := a.db.QueryContext(r.Context(), `SELECT path FROM snapshots WHERE camera_id = ?`, id)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			writeError(w, err, http.StatusInternalServerError)
			return
		}
		paths = append(paths, p)
	}
	rows.Close()

	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM events WHERE camera_id = ?`, id); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM snapshots WHERE camera_id = ?`, id); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	res, err := tx.ExecContext(r.Context(), `DELETE FROM cameras WHERE id = ?`, id)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.NotFound(w, r)
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}

	for _, p := range paths {
		_ = os.Remove(filepath.Join(a.dataDir, p))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if !a.authorizeCamera(r, id) {
		writeError(w, errors.New("invalid camera token"), http.StatusUnauthorized)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := a.db.ExecContext(r.Context(), `UPDATE cameras SET last_seen = ? WHERE id = ?`, now, id); err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"lastSeen": now}, http.StatusOK)
}

func (a *app) handleCreateEvent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if !a.authorizeCamera(r, id) {
		writeError(w, errors.New("invalid camera token"), http.StatusUnauthorized)
		return
	}

	var typ, message string
	var score float64
	var snapshot *multipart.FileHeader
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(12 << 20); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		typ = r.FormValue("type")
		message = r.FormValue("message")
		score, _ = strconv.ParseFloat(r.FormValue("score"), 64)
		if files := r.MultipartForm.File["snapshot"]; len(files) > 0 {
			snapshot = files[0]
		}
	} else {
		var req struct {
			Type    string  `json:"type"`
			Message string  `json:"message"`
			Score   float64 `json:"score"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		typ, message, score = req.Type, req.Message, req.Score
	}
	if typ == "" {
		typ = "motion"
	}

	var snapshotID *int64
	if snapshot != nil {
		sid, err := a.saveSnapshot(r.Context(), id, snapshot)
		if err != nil {
			writeError(w, err, http.StatusInternalServerError)
			return
		}
		snapshotID = &sid
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := a.db.ExecContext(r.Context(), `INSERT INTO events(camera_id, type, score, message, snapshot_id, created_at) VALUES(?, ?, ?, ?, ?, ?)`, id, typ, score, message, snapshotID, now)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	eventID, _ := res.LastInsertId()
	ev := event{ID: eventID, CameraID: id, Type: typ, Score: score, Message: message, SnapshotID: snapshotID, CreatedAt: now}
	if snapshotID != nil {
		ev.SnapshotURL = fmt.Sprintf("/api/snapshots/%d", *snapshotID)
	}
	writeJSON(w, ev, http.StatusCreated)
}

func (a *app) handleListEvents(w http.ResponseWriter, r *http.Request) {
	cameraID := r.URL.Query().Get("cameraId")
	args := []any{}
	query := `SELECT e.id, e.camera_id, e.type, e.score, e.message, e.snapshot_id, e.created_at
FROM events e`
	if cameraID != "" {
		query += ` WHERE e.camera_id = ?`
		args = append(args, cameraID)
	}
	query += ` ORDER BY e.created_at DESC LIMIT 200`
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	events := []event{}
	for rows.Next() {
		var ev event
		var sid sql.NullInt64
		if err := rows.Scan(&ev.ID, &ev.CameraID, &ev.Type, &ev.Score, &ev.Message, &sid, &ev.CreatedAt); err != nil {
			writeError(w, err, http.StatusInternalServerError)
			return
		}
		if sid.Valid {
			ev.SnapshotID = &sid.Int64
			ev.SnapshotURL = fmt.Sprintf("/api/snapshots/%d", sid.Int64)
		}
		events = append(events, ev)
	}
	writeJSON(w, events, http.StatusOK)
}

func (a *app) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, errors.New("invalid snapshot id"), http.StatusBadRequest)
		return
	}
	var rel string
	if err := a.db.QueryRowContext(r.Context(), `SELECT path FROM snapshots WHERE id = ?`, id).Scan(&rel); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	http.ServeFile(w, r, filepath.Join(a.dataDir, rel))
}

func (a *app) saveSnapshot(ctx context.Context, cameraID int64, fileHeader *multipart.FileHeader) (int64, error) {
	src, err := fileHeader.Open()
	if err != nil {
		return 0, err
	}
	defer src.Close()

	now := time.Now().UTC()
	name := fmt.Sprintf("%d-%s.jpg", cameraID, randomToken())
	rel := filepath.Join("snapshots", now.Format("2006-01-02"), name)
	abs := filepath.Join(a.dataDir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return 0, err
	}
	dst, err := os.Create(abs)
	if err != nil {
		return 0, err
	}
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return 0, err
	}
	res, err := a.db.ExecContext(ctx, `INSERT INTO snapshots(camera_id, path, created_at) VALUES(?, ?, ?)`, cameraID, rel, now.Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (a *app) authorizeCamera(r *http.Request, id int64) bool {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		return false
	}
	var exists int
	err := a.db.QueryRowContext(r.Context(), `SELECT 1 FROM cameras WHERE id = ? AND token = ?`, id, token).Scan(&exists)
	return err == nil
}

func parseID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, errors.New("invalid camera id"), http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func isOnline(lastSeen string) bool {
	if lastSeen == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, lastSeen)
	return err == nil && time.Since(t) < cameraOfflineTTL
}

func writeJSON(w http.ResponseWriter, v any, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error, status int) {
	writeJSON(w, map[string]string{"error": err.Error()}, status)
}

func randomToken() string {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func serveFrontend(w http.ResponseWriter, r *http.Request) {
	requestPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if requestPath == "." || requestPath == "" {
		requestPath = "index.html"
	}
	full := filepath.Join("dist", requestPath)
	if info, err := os.Stat(full); err == nil && !info.IsDir() {
		http.ServeFile(w, r, full)
		return
	}
	if _, err := os.Stat(filepath.Join("dist", "index.html")); err == nil {
		http.ServeFile(w, r, filepath.Join("dist", "index.html"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("PetWatch backend is running. Start the frontend with npm run dev or build it with npm run build."))
}

type signalMessage struct {
	Type     string          `json:"type"`
	CameraID string          `json:"cameraId"`
	From     string          `json:"from"`
	To       string          `json:"to,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

type signalClient struct {
	id       string
	role     string
	cameraID string
	conn     *websocket.Conn
	send     chan signalMessage
}

type signalingHub struct {
	mu       sync.RWMutex
	clients  map[string]map[string]*signalClient
	upgrader websocket.Upgrader
}

func newSignalingHub() *signalingHub {
	return &signalingHub{
		clients: map[string]map[string]*signalClient{},
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
}

func (h *signalingHub) handle(w http.ResponseWriter, r *http.Request) {
	cameraID := r.URL.Query().Get("cameraId")
	role := r.URL.Query().Get("role")
	if cameraID == "" || (role != "camera" && role != "viewer") {
		writeError(w, errors.New("cameraId and valid role are required"), http.StatusBadRequest)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	client := &signalClient{
		id:       randomToken(),
		role:     role,
		cameraID: cameraID,
		conn:     conn,
		send:     make(chan signalMessage, 16),
	}
	h.add(client)
	defer h.remove(client)

	go client.writeLoop()
	client.send <- signalMessage{Type: "ready", CameraID: cameraID, From: client.id}
	client.readLoop(h)
}

func (h *signalingHub) add(c *signalClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.cameraID] == nil {
		h.clients[c.cameraID] = map[string]*signalClient{}
	}
	h.clients[c.cameraID][c.id] = c
}

func (h *signalingHub) remove(c *signalClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if clients := h.clients[c.cameraID]; clients != nil {
		delete(clients, c.id)
		if len(clients) == 0 {
			delete(h.clients, c.cameraID)
		}
	}
	close(c.send)
	_ = c.conn.Close()
}

func (h *signalingHub) relay(from *signalClient, msg signalMessage) {
	msg.From = from.id
	msg.CameraID = from.cameraID
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, client := range h.clients[from.cameraID] {
		if client.id == from.id {
			continue
		}
		if msg.To != "" && msg.To != client.id {
			continue
		}
		if msg.To == "" && client.role == from.role {
			continue
		}
		select {
		case client.send <- msg:
		default:
		}
	}
}

func (c *signalClient) readLoop(h *signalingHub) {
	defer c.conn.Close()
	for {
		var msg signalMessage
		if err := c.conn.ReadJSON(&msg); err != nil {
			return
		}
		h.relay(c, msg)
	}
}

func (c *signalClient) writeLoop() {
	for msg := range c.send {
		if err := c.conn.WriteJSON(msg); err != nil {
			return
		}
	}
}
