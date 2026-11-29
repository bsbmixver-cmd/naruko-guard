package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler_RootReturnsHTML(t *testing.T) {
	h := Handler(Config{Token: "test-token-123"})
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	ct := w.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Fatalf("expected text/html, got %s", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Naruko Guard") {
		t.Fatal("response does not contain 'Naruko Guard'")
	}
	if !strings.Contains(body, "test-token-123") {
		t.Fatal("token not injected into page")
	}
}

func TestHandler_UIPathReturnsHTML(t *testing.T) {
	h := Handler(Config{Token: "tok"})
	req := httptest.NewRequest("GET", "/ui", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandler_UnknownPathReturns404(t *testing.T) {
	h := Handler(Config{Token: "tok"})
	req := httptest.NewRequest("GET", "/unknown", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}
