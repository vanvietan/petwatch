package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"
)

func newTestApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "petwatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{
		db:        db,
		dataDir:   dir,
		snapDir:   filepath.Join(dir, "snapshots"),
		signaling: newSignalingHub(),
	}
	if err := a.init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPairingTokenCanBeUsedOnce(t *testing.T) {
	a := newTestApp(t)
	mux := http.NewServeMux()
	a.routes(mux)

	createReq := httptest.NewRequest(http.MethodPost, "/api/pairing-tokens", nil)
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create token status = %d body = %s", createRec.Code, createRec.Body.String())
	}
	var token pairingToken
	if err := json.NewDecoder(createRec.Body).Decode(&token); err != nil {
		t.Fatal(err)
	}

	body := bytes.NewBufferString(`{"token":"` + token.Token + `","name":"Kitchen"}`)
	pairReq := httptest.NewRequest(http.MethodPost, "/api/cameras/pair", body)
	pairRec := httptest.NewRecorder()
	mux.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusCreated {
		t.Fatalf("pair status = %d body = %s", pairRec.Code, pairRec.Body.String())
	}

	againReq := httptest.NewRequest(http.MethodPost, "/api/cameras/pair", bytes.NewBufferString(`{"token":"`+token.Token+`","name":"Again"}`))
	againRec := httptest.NewRecorder()
	mux.ServeHTTP(againRec, againReq)
	if againRec.Code != http.StatusUnauthorized {
		t.Fatalf("second pair status = %d body = %s", againRec.Code, againRec.Body.String())
	}
}

func TestHeartbeatRequiresCameraToken(t *testing.T) {
	a := newTestApp(t)
	cameraID, cameraToken := insertCamera(t, a, "Living Room")
	mux := http.NewServeMux()
	a.routes(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/cameras/"+cameraID+"/heartbeat", nil)
	req.Header.Set("Authorization", "Bearer "+cameraToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d body = %s", rec.Code, rec.Body.String())
	}

	badReq := httptest.NewRequest(http.MethodPost, "/api/cameras/"+cameraID+"/heartbeat", nil)
	badReq.Header.Set("Authorization", "Bearer wrong")
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("bad heartbeat status = %d body = %s", badRec.Code, badRec.Body.String())
	}
}

func TestCreateMotionEventWithSnapshot(t *testing.T) {
	a := newTestApp(t)
	cameraID, cameraToken := insertCamera(t, a, "Hall")
	mux := http.NewServeMux()
	a.routes(mux)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("type", "motion")
	_ = writer.WriteField("score", "12.5")
	file, err := writer.CreateFormFile("snapshot", "motion.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("fake-jpeg"))
	_ = writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/cameras/"+cameraID+"/events", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+cameraToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("event status = %d body = %s", rec.Code, rec.Body.String())
	}
	var ev event
	if err := json.NewDecoder(rec.Body).Decode(&ev); err != nil {
		t.Fatal(err)
	}
	if ev.SnapshotID == nil || ev.SnapshotURL == "" {
		t.Fatalf("expected snapshot metadata, got %+v", ev)
	}
}

func insertCamera(t *testing.T, a *app, name string) (string, string) {
	t.Helper()
	token := randomToken()
	res, err := a.db.Exec(`INSERT INTO cameras(name, token, created_at, last_seen) VALUES(?, ?, '2026-06-20T00:00:00Z', '2026-06-20T00:00:00Z')`, name, token)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10), token
}
