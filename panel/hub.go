package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/viher3/gorat-server/features/filetransfer"
	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
	"github.com/viher3/gorat-server/storage"
)

// ── wsConn ─────────────────────────────────────────────────────────────

type wsConn struct {
	conn *websocket.Conn
	send chan []byte
}

// ── Hub ────────────────────────────────────────────────────────────────

// Hub manages browser WebSocket connections and bridges the TCP socket
// layer with the web panel.  It implements network.Notifier.
type Hub struct {
	mu         sync.RWMutex
	conns      map[*wsConn]bool
	tcpClients *network.Clients
	log        *slog.Logger
	store      storage.Store // nil = no persistence

	// Rate limiting: max commands per client per 60-second window.
	rateMu      sync.Mutex
	rateCount   map[string]int
	rateResetAt map[string]int64
	maxCmdRate  int

	transferMgr *filetransfer.Manager
}

func NewHub(clients *network.Clients, log *slog.Logger, store storage.Store) *Hub {
	return &Hub{
		conns:       make(map[*wsConn]bool),
		tcpClients:  clients,
		log:         log,
		store:       store,
		rateCount:   make(map[string]int),
		rateResetAt: make(map[string]int64),
		maxCmdRate:  30,
	}
}

// SetTransferManager connects the file transfer manager for panel actions.
func (h *Hub) SetTransferManager(mgr *filetransfer.Manager) {
	h.transferMgr = mgr
}

// ── Heartbeat ──────────────────────────────────────────────────────────

func (h *Hub) StartHeartbeat(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				h.broadcastClientList()
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (h *Hub) broadcastClientList() {
	all := h.tcpClients.GetAllClients()
	list := make([]map[string]any, 0, len(all))
	for _, c := range all {
		list = append(list, c.Info())
		// Persist latest metadata for connected clients.
		if h.store != nil && c.CheckIsConnected() {
			_ = h.store.UpsertClient(clientToRecord(c))
		}
	}
	h.Broadcast(map[string]any{
		"event":   "clients_list",
		"clients": list,
	})
}

// ── network.Notifier implementation ────────────────────────────────────

func (h *Hub) ClientConnected(clientID string, client *clientmodel.Client) {
	if h.store != nil {
		_ = h.store.UpsertClient(clientToRecord(client))
	}
	h.Broadcast(map[string]any{
		"event":     "client_connected",
		"client_id": clientID,
		"client":    client.Info(),
	})
}

func (h *Hub) ClientDisconnected(clientID string) {
	h.Broadcast(map[string]any{
		"event":     "client_disconnected",
		"client_id": clientID,
	})
}

func (h *Hub) ClientReconnected(clientID string, client *clientmodel.Client) {
	if h.store != nil {
		_ = h.store.UpsertClient(clientToRecord(client))
	}
	h.Broadcast(map[string]any{
		"event":     "client_reconnected",
		"client_id": clientID,
		"client":    client.Info(),
	})

	if h.transferMgr != nil {
		go h.transferMgr.ResumeClientTransfers(clientID)
	}
}

func (h *Hub) ClientMessage(clientID string, raw []byte) {
	var env struct {
		Action    string `json:"action"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(raw, &env)

	// For download responses, strip the bulky base64 content before
	// broadcasting to the panel and persisting to the DB.  The download
	// handler already saves the file and emits its own download_saved /
	// download_error events, so the panel doesn't need the raw bytes.
	panelRaw := raw
	if env.Action == "download" {
		panelRaw = stripDownloadContent(raw)
	}

	// Persist incoming message (without heavy download content).
	if h.store != nil {
		_ = h.store.LogCommand(storage.LogEntry{
			ClientID:  clientID,
			RequestID: env.RequestID,
			Direction: "received",
			Payload:   string(panelRaw),
			CreatedAt: time.Now().Unix(),
		})
	}

	event := map[string]any{
		"event":     "client_message",
		"client_id": clientID,
		"data":      json.RawMessage(panelRaw),
	}
	if env.RequestID != "" {
		event["request_id"] = env.RequestID
	}
	h.Broadcast(event)
}

// stripDownloadContent removes the base64 "content" field from a download
// response so the panel and DB only store lightweight metadata.
func stripDownloadContent(raw []byte) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}

	payloadRaw, ok := m["payload"]
	if !ok {
		return raw
	}

	var payload map[string]any
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		return raw
	}

	delete(payload, "content")

	newPayload, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	m["payload"] = newPayload

	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// ── WebSocket lifecycle ────────────────────────────────────────────────

func (h *Hub) register(ws *wsConn) {
	h.mu.Lock()
	h.conns[ws] = true
	h.mu.Unlock()
}

func (h *Hub) unregister(ws *wsConn) {
	h.mu.Lock()
	if _, ok := h.conns[ws]; ok {
		delete(h.conns, ws)
		close(ws.send)
	}
	h.mu.Unlock()
}

// Broadcast sends an event to all connected panel WebSocket clients.
func (h *Hub) Broadcast(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		h.log.Error("marshal error", "error", err)
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ws := range h.conns {
		select {
		case ws.send <- data:
		default:
		}
	}
}

func (h *Hub) ServeWS(conn *websocket.Conn) {
	ws := &wsConn{
		conn: conn,
		send: make(chan []byte, 256),
	}
	h.register(ws)
	go h.writePump(ws)
	h.readPump(ws)
}

func (h *Hub) writePump(ws *wsConn) {
	defer ws.conn.Close()
	for msg := range ws.send {
		if err := ws.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
			return
		}
	}
}

func (h *Hub) readPump(ws *wsConn) {
	defer func() {
		h.unregister(ws)
		ws.conn.Close()
	}()
	for {
		_, raw, err := ws.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				h.log.Error("ws read error", "error", err)
			}
			return
		}
		h.handleBrowserMessage(ws, raw)
	}
}

// ── Browser → Server commands ──────────────────────────────────────────

func (h *Hub) handleBrowserMessage(sender *wsConn, raw []byte) {
	var msg struct {
		Action   string          `json:"action"`
		ClientID string          `json:"client_id"`
		Command  json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		h.log.Error("bad browser msg", "error", err)
		return
	}

	switch msg.Action {
	case "send_command":
		h.handleSendCommand(sender, msg.ClientID, msg.Command)
	case "list_clients":
		h.handleListClients(sender)
	case "rename_client":
		var rename struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &rename)
		h.handleRenameClient(sender, msg.ClientID, rename.Name)
	case "delete_client":
		h.handleDeleteClient(sender, msg.ClientID)
	case "clear_history":
		h.handleClearHistory(sender, msg.ClientID)
	case "request_file_transfer":
		h.handleRequestFileTransfer(sender, raw)
	case "cancel_transfer":
		h.handleCancelTransfer(sender, raw)
	case "list_transfers":
		h.handleListTransfers(sender)
	default:
		h.log.Warn("unknown browser action", "action", msg.Action)
	}
}

func (h *Hub) handleSendCommand(sender *wsConn, clientID string, command json.RawMessage) {
	client, ok := h.tcpClients.GetClient(clientID)
	if !ok {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client not found: " + clientID,
		})
		return
	}

	if !h.allowCommand(clientID) {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "rate limit exceeded for " + clientID,
		})
		return
	}

	requestID := generateRequestID()
	enriched, err := injectRequestID(command, requestID)
	if err != nil {
		enriched = command
		requestID = ""
	}

	if err := client.Send(enriched); err != nil {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "send failed: " + err.Error(),
		})
		return
	}

	// Persist the sent command.
	if h.store != nil {
		_ = h.store.LogCommand(storage.LogEntry{
			ClientID:  clientID,
			RequestID: requestID,
			Direction: "sent",
			Payload:   string(enriched),
			CreatedAt: time.Now().Unix(),
		})
	}

	h.sendToWS(sender, map[string]any{
		"event":      "command_sent",
		"client_id":  clientID,
		"request_id": requestID,
	})
}

func (h *Hub) handleListClients(sender *wsConn) {
	all := h.tcpClients.GetAllClients()
	list := make([]map[string]any, 0, len(all))
	for _, c := range all {
		list = append(list, c.Info())
	}
	h.sendToWS(sender, map[string]any{
		"event":   "clients_list",
		"clients": list,
	})
}

func (h *Hub) handleRenameClient(sender *wsConn, clientID, newName string) {
	if clientID == "" || newName == "" {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client_id and name are required",
		})
		return
	}

	client, ok := h.tcpClients.GetClient(clientID)
	if !ok {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client not found: " + clientID,
		})
		return
	}

	client.Name = newName

	if h.store != nil {
		if err := h.store.RenameClient(clientID, newName); err != nil {
			h.log.Error("rename client failed", "error", err)
		}
	}

	h.Broadcast(map[string]any{
		"event":     "client_renamed",
		"client_id": clientID,
		"name":      newName,
	})
}

func (h *Hub) handleDeleteClient(sender *wsConn, clientID string) {
	if clientID == "" {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client_id is required",
		})
		return
	}

	if client, ok := h.tcpClients.GetClient(clientID); ok {
		client.Close()
	}
	h.tcpClients.RemoveClient(clientID)

	if h.store != nil {
		if err := h.store.DeleteClient(clientID); err != nil {
			h.log.Error("delete client failed", "error", err)
		}
	}

	h.Broadcast(map[string]any{
		"event":     "client_deleted",
		"client_id": clientID,
	})
}

func (h *Hub) handleClearHistory(sender *wsConn, clientID string) {
	if clientID == "" {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client_id is required",
		})
		return
	}

	if h.store != nil {
		if err := h.store.ClearCommandLog(clientID); err != nil {
			h.log.Error("clear history failed", "error", err)
			h.sendToWS(sender, map[string]any{
				"event":   "error",
				"message": "clear history failed: " + err.Error(),
			})
			return
		}
	}

	h.Broadcast(map[string]any{
		"event":     "history_cleared",
		"client_id": clientID,
	})
}

// ── File transfer actions ─────────────────────────────────────────────

func (h *Hub) handleRequestFileTransfer(sender *wsConn, raw []byte) {
	if h.transferMgr == nil {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "file transfer not available (no database)",
		})
		return
	}

	var req struct {
		ClientID   string `json:"client_id"`
		SourcePath string `json:"source_path"`
		DestPath   string `json:"dest_path"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		h.sendToWS(sender, map[string]any{"event": "error", "message": "invalid request"})
		return
	}
	if req.ClientID == "" || req.SourcePath == "" || req.DestPath == "" {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "client_id, source_path and dest_path are required",
		})
		return
	}

	transferID, err := h.transferMgr.RequestTransfer(req.ClientID, req.SourcePath, req.DestPath)
	if err != nil {
		h.sendToWS(sender, map[string]any{"event": "error", "message": err.Error()})
		return
	}

	h.Broadcast(map[string]any{
		"event":       "transfer_requested",
		"transfer_id": transferID,
		"client_id":   req.ClientID,
		"source_path": req.SourcePath,
		"dest_path":   req.DestPath,
	})
}

func (h *Hub) handleCancelTransfer(sender *wsConn, raw []byte) {
	if h.transferMgr == nil {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "file transfer not available",
		})
		return
	}

	var req struct {
		TransferID string `json:"transfer_id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || req.TransferID == "" {
		h.sendToWS(sender, map[string]any{
			"event":   "error",
			"message": "transfer_id is required",
		})
		return
	}

	if err := h.transferMgr.CancelTransfer(req.TransferID); err != nil {
		h.sendToWS(sender, map[string]any{"event": "error", "message": err.Error()})
		return
	}

	h.Broadcast(map[string]any{
		"event":       "transfer_cancelled",
		"transfer_id": req.TransferID,
	})
}

func (h *Hub) handleListTransfers(sender *wsConn) {
	if h.transferMgr == nil {
		h.sendToWS(sender, map[string]any{
			"event":     "transfers_list",
			"transfers": []any{},
		})
		return
	}

	transfers, err := h.transferMgr.ListTransfers(100, 0)
	if err != nil {
		h.sendToWS(sender, map[string]any{"event": "error", "message": err.Error()})
		return
	}
	h.sendToWS(sender, map[string]any{
		"event":     "transfers_list",
		"transfers": transfers,
	})
}

// ── Rate limiting ──────────────────────────────────────────────────────

func (h *Hub) allowCommand(clientID string) bool {
	if h.maxCmdRate <= 0 {
		return true
	}
	h.rateMu.Lock()
	defer h.rateMu.Unlock()

	now := time.Now().Unix()
	if now >= h.rateResetAt[clientID] {
		h.rateCount[clientID] = 0
		h.rateResetAt[clientID] = now + 60
	}
	if h.rateCount[clientID] >= h.maxCmdRate {
		return false
	}
	h.rateCount[clientID]++
	return true
}

// ── Helpers ────────────────────────────────────────────────────────────

func (h *Hub) sendToWS(ws *wsConn, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case ws.send <- data:
	default:
	}
}

func generateRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func injectRequestID(raw json.RawMessage, id string) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	m["request_id"] = id
	return json.Marshal(m)
}

func clientToRecord(c *clientmodel.Client) storage.ClientRecord {
	return storage.ClientRecord{
		ID:        c.ID,
		Name:      c.Name,
		Hostname:  c.Hostname,
		OS:        c.OS,
		PublicIP:  c.PublicIP,
		PrivateIP: c.PrivateIP,
		FirstSeen: c.LastSeen, // preserved on UPDATE by the UPSERT SQL
		LastSeen:  c.LastSeen,
	}
}
