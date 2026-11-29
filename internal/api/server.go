package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/bsbmixver-cmd/naruko-guard/internal/web"
)

type MountFunc func(serial string) error
type UnmountFunc func(ctx context.Context, serial string) error
type StatusFunc func() StatusResponse
type DiskStatusFunc func(serial string) *DiskStatus
type ResetAlertFunc func() bool // FIX穴3: alert reset

type DiskStatus struct {
	Serial      string    `json:"serial"`
	Name        string    `json:"name"`
	Mounted     bool      `json:"mounted"`
	LastMount   time.Time `json:"last_mount,omitempty"`
	LastUnmount time.Time `json:"last_unmount,omitempty"`
}

type StatusResponse struct {
	Canary string       `json:"canary"`
	Disks  []DiskStatus `json:"disks"`
}

type Server struct {
	listen         string
	token          string
	logger         *slog.Logger
	mount          MountFunc
	unmount        UnmountFunc
	status         StatusFunc
	diskStatus     DiskStatusFunc
	resetAlert     ResetAlertFunc // FIX穴3
	unmountTimeout time.Duration  // FIX穴7
	server         *http.Server
}

func NewServer(listen, token string, logger *slog.Logger, mount MountFunc, unmount UnmountFunc, status StatusFunc, diskStatus DiskStatusFunc, resetAlert ResetAlertFunc, unmountTimeout time.Duration) *Server {
	if unmountTimeout == 0 {
		unmountTimeout = 10 * time.Minute
	}
	return &Server{
		listen:         listen,
		token:          token,
		logger:         logger,
		mount:          mount,
		unmount:        unmount,
		status:         status,
		diskStatus:     diskStatus,
		resetAlert:     resetAlert,
		unmountTimeout: unmountTimeout,
	}
}

func (s *Server) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/mount", s.authMiddleware(s.handleMount))
	mux.HandleFunc("POST /api/v1/unmount", s.authMiddleware(s.handleUnmount))
	mux.HandleFunc("POST /api/v1/reset-alert", s.authMiddleware(s.handleResetAlert)) // FIX穴3
	mux.HandleFunc("GET /api/v1/status", s.authMiddleware(s.handleStatus))
	mux.HandleFunc("GET /api/v1/status/", s.authMiddleware(s.handleDiskStatus))

	// Web UI (no auth — localhost only, token injected into page)
	mux.Handle("/", web.Handler(web.Config{Token: s.token}))

	// Ensure localhost-only binding
	host, _, _ := net.SplitHostPort(s.listen)
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		s.listen = "127.0.0.1:19840"
		s.logger.Warn("overriding listen address to localhost", "listen", s.listen)
	}

	s.server = &http.Server{
		Addr:    s.listen,
		Handler: mux,
	}

	s.logger.Info("API server starting", "listen", s.listen)
	go func() {
		if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			s.logger.Error("API server error", "error", err)
		}
	}()
	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		expected := "Bearer " + s.token
		if auth != expected {
			s.jsonError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

type diskRequest struct {
	Disk string `json:"disk"`
}

func (s *Server) handleMount(w http.ResponseWriter, r *http.Request) {
	var req diskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Disk == "" {
		s.jsonError(w, http.StatusBadRequest, "disk serial is required")
		return
	}

	s.logger.Info("API mount request", "disk", req.Disk)
	if err := s.mount(req.Disk); err != nil {
		s.logger.Error("API mount failed", "disk", req.Disk, "error", err)
		s.jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.jsonOK(w, map[string]string{"status": "mounted", "disk": req.Disk})
}

func (s *Server) handleUnmount(w http.ResponseWriter, r *http.Request) {
	var req diskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Disk == "" {
		s.jsonError(w, http.StatusBadRequest, "disk serial is required")
		return
	}

	s.logger.Info("API unmount request", "disk", req.Disk)
	// FIX穴7: Use independent context — HTTP request context may timeout before I/O guard completes
	ctx, cancel := context.WithTimeout(context.Background(), s.unmountTimeout)
	defer cancel()
	if err := s.unmount(ctx, req.Disk); err != nil {
		s.logger.Error("API unmount failed", "disk", req.Disk, "error", err)
		s.jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.jsonOK(w, map[string]string{"status": "unmounted", "disk": req.Disk})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	resp := s.status()
	s.jsonOK(w, resp)
}

func (s *Server) handleDiskStatus(w http.ResponseWriter, r *http.Request) {
	// Extract serial from path: /api/v1/status/{serial}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 5 || parts[4] == "" {
		s.jsonError(w, http.StatusBadRequest, "disk serial required in path")
		return
	}
	serial := parts[4]

	disk := s.diskStatus(serial)
	if disk == nil {
		s.jsonError(w, http.StatusNotFound, "disk not found")
		return
	}
	s.jsonOK(w, disk)
}

// FIX穴3: Reset alert status
func (s *Server) handleResetAlert(w http.ResponseWriter, r *http.Request) {
	s.logger.Info("API reset-alert request")
	if s.resetAlert() {
		s.jsonOK(w, map[string]string{"status": "alert_cleared"})
	} else {
		s.jsonOK(w, map[string]string{"status": "no_active_alert"})
	}
}

func (s *Server) jsonOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func (s *Server) jsonError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}
