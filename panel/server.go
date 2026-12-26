package panel

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/viher3/gorat-server/network"
	"github.com/viher3/gorat-server/storage"
)

//go:embed static
var staticFiles embed.FS

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// StartServer runs the HTTP server that serves the web panel UI,
// the WebSocket endpoint and the REST API.
func StartServer(ctx context.Context, address string, log *slog.Logger, clients *network.Clients, hub *Hub, token string, store storage.Store, tlsCert, tlsKey string) error {
	mux := http.NewServeMux()

	// ── WebSocket ──────────────────────────────────────────────
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Error("ws upgrade failed", "error", err)
			return
		}
		log.Info("browser connected", "remote_addr", r.RemoteAddr)
		hub.ServeWS(conn)
	})

	// ── REST: list all clients ─────────────────────────────────
	mux.HandleFunc("/api/clients", func(w http.ResponseWriter, r *http.Request) {
		all := clients.GetAllClients()
		list := make([]map[string]any, 0, len(all))
		for _, c := range all {
			list = append(list, c.Info())
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(list)
	})

	// ── REST: command log for a single client ──────────────────
	// GET    /api/clients/{id}/log?limit=200&offset=0
	// DELETE /api/clients/{id}/log
	mux.HandleFunc("/api/clients/", func(w http.ResponseWriter, r *http.Request) {
		// Parse "/{id}/log" after the prefix.
		path := strings.TrimPrefix(r.URL.Path, "/api/clients/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) != 2 || parts[1] != "log" {
			http.NotFound(w, r)
			return
		}
		clientID := parts[0]
		if clientID == "" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodDelete {
			if store == nil {
				json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			if err := store.ClearCommandLog(clientID); err != nil {
				log.Error("clear history error", "error", err)
				http.Error(w, `{"error":"db error"}`, http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}

		if store == nil {
			json.NewEncoder(w).Encode([]any{})
			return
		}

		limit := 200
		offset := 0
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
				limit = n
			}
		}
		if v := r.URL.Query().Get("offset"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				offset = n
			}
		}

		entries, err := store.GetCommandLog(clientID, limit, offset)
		if err != nil {
			log.Error("db query error", "error", err)
			http.Error(w, `{"error":"db error"}`, http.StatusInternalServerError)
			return
		}
		if entries == nil {
			entries = []storage.LogEntry{}
		}
		json.NewEncoder(w).Encode(entries)
	})

	// ── Static files (the SPA) ─────────────────────────────────
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return err
	}
	mux.Handle("/", http.FileServer(http.FS(staticFS)))

	// Auth middleware (wraps everything if a token is set).
	var handler http.Handler = mux
	if token != "" {
		handler = authMiddleware(token, mux)
		log.Info("panel authentication enabled")
	}

	srv := &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if tlsCert != "" && tlsKey != "" {
		log.Info("panel server listening (TLS)", "address", address)
		if err := srv.ListenAndServeTLS(tlsCert, tlsKey); errors.Is(err, http.ErrServerClosed) {
			return nil
		} else {
			return err
		}
	}

	log.Info("panel server listening", "address", address)
	if err := srv.ListenAndServe(); errors.Is(err, http.ErrServerClosed) {
		return nil
	} else {
		return err
	}
}

// authMiddleware checks for a bearer token on /api/* and /ws endpoints.
func authMiddleware(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		needsAuth := path == "/ws" ||
			(len(path) >= 5 && path[:5] == "/api/")
		if !needsAuth {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") == "Bearer "+token ||
			r.URL.Query().Get("token") == token {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	})
}
