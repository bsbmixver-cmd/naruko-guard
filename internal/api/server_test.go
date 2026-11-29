package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

var discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

const testToken = "test-secret-token"

// ---------- mock helpers ----------

type mockFuncs struct {
	mu             sync.Mutex
	mountCalled    string
	unmountCalled  string
	unmountCtx     context.Context
	mountErr       error
	unmountErr     error
	statusResp     StatusResponse
	diskStatusResp *DiskStatus
	resetAlertResp bool
}

func (m *mockFuncs) mount(serial string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mountCalled = serial
	return m.mountErr
}

func (m *mockFuncs) unmount(ctx context.Context, serial string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.unmountCalled = serial
	m.unmountCtx = ctx
	return m.unmountErr
}

func (m *mockFuncs) status() StatusResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusResp
}

func (m *mockFuncs) diskStatus(serial string) *DiskStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.diskStatusResp
}

func (m *mockFuncs) resetAlert() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resetAlertResp
}

func newTestServer(m *mockFuncs) *Server {
	return NewServer(
		"127.0.0.1:0",
		testToken,
		discardLogger,
		m.mount,
		m.unmount,
		m.status,
		m.diskStatus,
		m.resetAlert,
		5*time.Second,
	)
}

func authReq(method, url string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, url, body)
	req.Header.Set("Authorization", "Bearer "+testToken)
	return req
}

func jsonBody(disk string) *bytes.Buffer {
	b, _ := json.Marshal(diskRequest{Disk: disk})
	return bytes.NewBuffer(b)
}

func decodeBody(t *testing.T, r *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		t.Fatalf("failed to decode response body: %v", err)
	}
	return m
}

// ========== 1. Auth middleware ==========

func TestAuthMiddleware_MissingToken(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	handler := srv.authMiddleware(srv.handleStatus)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/status", nil) // no Authorization header
	handler(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["error"] != "unauthorized" {
		t.Fatalf("expected unauthorized error, got %v", body["error"])
	}
}

func TestAuthMiddleware_WrongToken(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	handler := srv.authMiddleware(srv.handleStatus)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/status", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	handler(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestAuthMiddleware_CorrectToken(t *testing.T) {
	m := &mockFuncs{
		statusResp: StatusResponse{Canary: "alive", Disks: []DiskStatus{}},
	}
	srv := newTestServer(m)

	handler := srv.authMiddleware(srv.handleStatus)
	w := httptest.NewRecorder()
	req := authReq("GET", "/api/v1/status", nil)
	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

// ========== 2. handleMount ==========

func TestHandleMount_ValidRequest(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/mount", jsonBody("DISK123"))
	srv.handleMount(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["status"] != "mounted" {
		t.Fatalf("expected status=mounted, got %v", body["status"])
	}
	if body["disk"] != "DISK123" {
		t.Fatalf("expected disk=DISK123, got %v", body["disk"])
	}
	if m.mountCalled != "DISK123" {
		t.Fatalf("mount was not called with correct serial: %s", m.mountCalled)
	}
}

func TestHandleMount_MissingDisk(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/mount", jsonBody(""))
	srv.handleMount(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["error"] != "disk serial is required" {
		t.Fatalf("unexpected error message: %v", body["error"])
	}
}

func TestHandleMount_MountError(t *testing.T) {
	m := &mockFuncs{mountErr: fmt.Errorf("mount failed: device busy")}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/mount", jsonBody("DISK123"))
	srv.handleMount(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

func TestHandleMount_InvalidBody(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/mount", bytes.NewBufferString("not json"))
	srv.handleMount(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// ========== 3. handleUnmount — Hole 7 fix: independent context ==========

func TestHandleUnmount_IndependentContext(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/unmount", jsonBody("DISK456"))

	srv.handleUnmount(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	// Verify the unmount function received a non-nil context
	if m.unmountCtx == nil {
		t.Fatal("unmount was called with nil context")
	}

	// Verify the context is NOT the HTTP request context (Hole 7 fix).
	// The handler must use context.Background() with a timeout, not r.Context().
	if m.unmountCtx == req.Context() {
		t.Fatal("unmount received the HTTP request context — Hole 7 fix not applied")
	}

	// Verify the context has a deadline (from unmountTimeout)
	deadline, hasDeadline := m.unmountCtx.Deadline()
	if !hasDeadline {
		t.Fatal("unmount context has no deadline — expected timeout from unmountTimeout")
	}
	// The deadline should be roughly unmountTimeout (5s) from now, not in the past
	if time.Until(deadline) <= 0 {
		t.Fatal("unmount context deadline is already expired")
	}
	if time.Until(deadline) > 6*time.Second {
		t.Fatalf("unmount context deadline too far in the future: %v", deadline)
	}
}

func TestHandleUnmount_MissingDisk(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/unmount", jsonBody(""))
	srv.handleUnmount(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleUnmount_Error(t *testing.T) {
	m := &mockFuncs{unmountErr: fmt.Errorf("unmount failed")}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/unmount", jsonBody("DISK456"))
	srv.handleUnmount(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

// ========== 4. handleResetAlert — Hole 3 fix ==========

func TestHandleResetAlert_AlertActive(t *testing.T) {
	m := &mockFuncs{resetAlertResp: true}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/reset-alert", nil)
	srv.handleResetAlert(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["status"] != "alert_cleared" {
		t.Fatalf("expected alert_cleared, got %v", body["status"])
	}
}

func TestHandleResetAlert_NoActiveAlert(t *testing.T) {
	m := &mockFuncs{resetAlertResp: false}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("POST", "/api/v1/reset-alert", nil)
	srv.handleResetAlert(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["status"] != "no_active_alert" {
		t.Fatalf("expected no_active_alert, got %v", body["status"])
	}
}

// ========== 5. handleStatus ==========

func TestHandleStatus_CorrectJSON(t *testing.T) {
	now := time.Now()
	m := &mockFuncs{
		statusResp: StatusResponse{
			Canary: "alive",
			Disks: []DiskStatus{
				{Serial: "AAA", Name: "backup1", Mounted: true, LastMount: now},
				{Serial: "BBB", Name: "backup2", Mounted: false, LastUnmount: now},
			},
		},
	}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("GET", "/api/v1/status", nil)
	srv.handleStatus(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp StatusResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode status response: %v", err)
	}
	if resp.Canary != "alive" {
		t.Fatalf("expected canary=alive, got %s", resp.Canary)
	}
	if len(resp.Disks) != 2 {
		t.Fatalf("expected 2 disks, got %d", len(resp.Disks))
	}
	if resp.Disks[0].Serial != "AAA" || resp.Disks[1].Serial != "BBB" {
		t.Fatalf("unexpected disk serials: %v", resp.Disks)
	}
	if !resp.Disks[0].Mounted {
		t.Fatal("expected disk AAA to be mounted")
	}
	if resp.Disks[1].Mounted {
		t.Fatal("expected disk BBB to be unmounted")
	}
}

// ========== 6. handleDiskStatus ==========

func TestHandleDiskStatus_Found(t *testing.T) {
	m := &mockFuncs{
		diskStatusResp: &DiskStatus{Serial: "XYZ", Name: "data", Mounted: true},
	}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("GET", "/api/v1/status/XYZ", nil)
	srv.handleDiskStatus(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var ds DiskStatus
	if err := json.NewDecoder(w.Body).Decode(&ds); err != nil {
		t.Fatalf("failed to decode disk status: %v", err)
	}
	if ds.Serial != "XYZ" {
		t.Fatalf("expected serial=XYZ, got %s", ds.Serial)
	}
}

func TestHandleDiskStatus_NotFound(t *testing.T) {
	m := &mockFuncs{diskStatusResp: nil}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("GET", "/api/v1/status/UNKNOWN", nil)
	srv.handleDiskStatus(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
	body := decodeBody(t, w)
	if body["error"] != "disk not found" {
		t.Fatalf("expected 'disk not found', got %v", body["error"])
	}
}

func TestHandleDiskStatus_MissingSerial(t *testing.T) {
	m := &mockFuncs{}
	srv := newTestServer(m)

	w := httptest.NewRecorder()
	req := authReq("GET", "/api/v1/status/", nil)
	srv.handleDiskStatus(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// ========== 7. Localhost-only binding ==========

func TestLocalhostOnly_OverridesNonLocalhost(t *testing.T) {
	m := &mockFuncs{}
	srv := NewServer(
		"0.0.0.0:19840",
		testToken,
		discardLogger,
		m.mount,
		m.unmount,
		m.status,
		m.diskStatus,
		m.resetAlert,
		5*time.Second,
	)

	// Start triggers the localhost override logic
	if err := srv.Start(); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer srv.Stop(context.Background())

	if srv.listen != "127.0.0.1:19840" {
		t.Fatalf("expected listen to be overridden to 127.0.0.1:19840, got %s", srv.listen)
	}
}

func TestLocalhostOnly_PreservesLocalhost(t *testing.T) {
	m := &mockFuncs{}
	srv := NewServer(
		"127.0.0.1:9999",
		testToken,
		discardLogger,
		m.mount,
		m.unmount,
		m.status,
		m.diskStatus,
		m.resetAlert,
		5*time.Second,
	)

	// Start should keep 127.0.0.1 unchanged
	if err := srv.Start(); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer srv.Stop(context.Background())

	if srv.listen != "127.0.0.1:9999" {
		t.Fatalf("expected listen to remain 127.0.0.1:9999, got %s", srv.listen)
	}
}

// ========== unmountTimeout default ==========

func TestNewServer_DefaultUnmountTimeout(t *testing.T) {
	m := &mockFuncs{}
	srv := NewServer(
		"127.0.0.1:0",
		testToken,
		discardLogger,
		m.mount,
		m.unmount,
		m.status,
		m.diskStatus,
		m.resetAlert,
		0, // zero should default to 10 minutes
	)

	if srv.unmountTimeout != 10*time.Minute {
		t.Fatalf("expected default unmountTimeout=10m, got %v", srv.unmountTimeout)
	}
}
