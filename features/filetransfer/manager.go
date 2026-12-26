package filetransfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/viher3/gorat-server/network"
	"github.com/viher3/gorat-server/storage"
)

const (
	StatusPending     = "PENDING"
	StatusInProgress  = "IN_PROGRESS"
	StatusInterrupted = "INTERRUPTED"
	StatusResuming    = "RESUMING"
	StatusCompleted   = "COMPLETED"
	StatusFailed      = "FAILED"
	StatusCancelled   = "CANCELLED"

	staleTimeout = 5 * time.Minute
)

type TransferConfig struct {
	TransferDir string
	MaxFileSize int64
	ChunkSize   int
}

type Manager struct {
	store   storage.Store
	clients *network.Clients
	cfg     TransferConfig
	log     *slog.Logger

	// fileLocks prevents concurrent writes to the same destination.
	fileLocks sync.Map // dest path → *sync.Mutex

	broadcast     func(v any) // sends events to web panel
	lastBroadcast sync.Map    // transferID → int64 (unix millis) for throttling
}

func NewManager(store storage.Store, clients *network.Clients, cfg TransferConfig, log *slog.Logger) *Manager {
	return &Manager{
		store:   store,
		clients: clients,
		cfg:     cfg,
		log:     log,
	}
}

// SetBroadcaster connects a function that sends events to the web panel.
func (m *Manager) SetBroadcaster(fn func(v any)) {
	m.broadcast = fn
}

func (m *Manager) emitProgress(rec storage.TransferRecord) {
	if m.broadcast == nil {
		return
	}
	now := time.Now().UnixMilli()
	if last, ok := m.lastBroadcast.Load(rec.ID); ok && now-last.(int64) < 250 {
		return
	}
	m.lastBroadcast.Store(rec.ID, now)
	m.broadcast(map[string]any{
		"event":          "transfer_progress",
		"client_id":      rec.ClientID,
		"transfer_id":    rec.ID,
		"source_path":    rec.SourcePath,
		"bytes_received": rec.BytesReceived,
		"total_size":     rec.TotalSize,
	})
}

// StartTimeoutMonitor marks stale IN_PROGRESS transfers as INTERRUPTED.
func (m *Manager) StartTimeoutMonitor(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.markStaleTransfers()
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (m *Manager) markStaleTransfers() {
	transfers, err := m.store.ListTransfers(500, 0)
	if err != nil {
		m.log.Error("failed to list transfers for timeout check", "error", err)
		return
	}
	cutoff := time.Now().Add(-staleTimeout).Unix()
	for _, t := range transfers {
		if t.Status == StatusInProgress && t.UpdatedAt < cutoff {
			t.Status = StatusInterrupted
			t.UpdatedAt = time.Now().Unix()
			if err := m.store.UpdateTransfer(t); err != nil {
				m.log.Error("failed to mark transfer interrupted", "id", t.ID, "error", err)
			} else {
				m.log.Info("transfer marked interrupted (stale)", "id", t.ID)
			}
		}
	}
}

// RequestTransfer creates a new transfer and sends request_file to the client.
func (m *Manager) RequestTransfer(clientID, sourcePath, destPath string) (string, error) {
	client, ok := m.clients.GetClient(clientID)
	if !ok {
		return "", fmt.Errorf("client not found: %s", clientID)
	}

	safeDest, err := m.validateDestPath(destPath)
	if err != nil {
		return "", err
	}

	if _, err := os.Stat(safeDest); err == nil {
		return "", fmt.Errorf("destination file already exists: %s", destPath)
	}

	transferID := generateTransferID()
	partPath := safeDest + ".part"
	now := time.Now().Unix()

	rec := storage.TransferRecord{
		ID:         transferID,
		ClientID:   clientID,
		SourcePath: sourcePath,
		DestPath:   safeDest,
		Status:     StatusPending,
		ChunkSize:  m.cfg.ChunkSize,
		PartPath:   partPath,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := m.store.CreateTransfer(rec); err != nil {
		return "", fmt.Errorf("failed to persist transfer: %w", err)
	}

	if err := client.SendEnvelope("request_file", "", map[string]any{
		"transfer_id": transferID,
		"source_path": sourcePath,
		"chunk_size":  m.cfg.ChunkSize,
	}); err != nil {
		rec.Status = StatusFailed
		rec.Error = "failed to send request: " + err.Error()
		rec.UpdatedAt = time.Now().Unix()
		_ = m.store.UpdateTransfer(rec)
		return "", fmt.Errorf("failed to send request_file: %w", err)
	}

	m.log.Info("transfer requested",
		"id", transferID, "client", clientID,
		"source", sourcePath, "dest", safeDest)
	return transferID, nil
}

// HandleMetadata processes a file_metadata response from the client.
func (m *Manager) HandleMetadata(cmd FileMetadataCommand) error {
	rec, err := m.store.GetTransfer(cmd.TransferID)
	if err != nil {
		return fmt.Errorf("transfer not found: %s", cmd.TransferID)
	}

	if cmd.Error != "" {
		rec.Status = StatusFailed
		rec.Error = cmd.Error
		rec.UpdatedAt = time.Now().Unix()
		return m.store.UpdateTransfer(rec)
	}

	if cmd.Size > m.cfg.MaxFileSize {
		rec.Status = StatusFailed
		rec.Error = fmt.Sprintf("file too large: %d bytes (max %d)", cmd.Size, m.cfg.MaxFileSize)
		rec.UpdatedAt = time.Now().Unix()
		_ = m.store.UpdateTransfer(rec)
		return m.sendCancel(rec, rec.Error)
	}

	offset := int64(0)

	// Resume logic: if we already have partial data and file hasn't changed.
	if rec.Status == StatusInterrupted || rec.Status == StatusResuming {
		if rec.SHA256 == cmd.SHA256 && rec.TotalSize == cmd.Size {
			info, statErr := os.Stat(rec.PartPath)
			if statErr == nil {
				offset = info.Size()
				if offset > cmd.Size {
					offset = 0
				}
			}
		} else {
			// File changed — restart.
			_ = os.Remove(rec.PartPath)
			offset = 0
		}
	}

	rec.TotalSize = cmd.Size
	rec.SHA256 = cmd.SHA256
	rec.FileModTime = cmd.ModTime
	rec.BytesReceived = offset
	rec.Status = StatusInProgress
	rec.UpdatedAt = time.Now().Unix()

	if err := m.store.UpdateTransfer(rec); err != nil {
		return fmt.Errorf("failed to update transfer: %w", err)
	}

	client, ok := m.clients.GetClient(rec.ClientID)
	if !ok {
		return fmt.Errorf("client disconnected: %s", rec.ClientID)
	}

	if err := client.SendEnvelope("transfer_start", "", map[string]any{
		"transfer_id": rec.ID,
		"offset":      offset,
		"chunk_size":  rec.ChunkSize,
	}); err != nil {
		return fmt.Errorf("failed to send transfer_start: %w", err)
	}

	if m.broadcast != nil {
		m.broadcast(map[string]any{
			"event":          "transfer_started",
			"client_id":      rec.ClientID,
			"transfer_id":    rec.ID,
			"source_path":    rec.SourcePath,
			"bytes_received": offset,
			"total_size":     rec.TotalSize,
		})
	}

	m.log.Info("transfer started",
		"id", rec.ID, "size", rec.TotalSize, "offset", offset)
	return nil
}

// HandleChunk processes a transfer_chunk from the client.
func (m *Manager) HandleChunk(cmd TransferChunkCommand, data []byte) error {
	rec, err := m.store.GetTransfer(cmd.TransferID)
	if err != nil {
		return fmt.Errorf("transfer not found: %s", cmd.TransferID)
	}

	if rec.Status != StatusInProgress {
		return fmt.Errorf("transfer %s not in progress (status: %s)", rec.ID, rec.Status)
	}

	// Idempotent: if this chunk was already received, just ack.
	if cmd.Offset < rec.BytesReceived {
		return m.sendChunkAck(rec)
	}

	if cmd.Offset != rec.BytesReceived {
		return fmt.Errorf("unexpected offset: got %d, want %d", cmd.Offset, rec.BytesReceived)
	}

	// Acquire per-file lock to prevent concurrent writes.
	lockI, _ := m.fileLocks.LoadOrStore(rec.PartPath, &sync.Mutex{})
	lock := lockI.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	dir := filepath.Dir(rec.PartPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	f, err := os.OpenFile(rec.PartPath, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open part file: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(cmd.Offset, io.SeekStart); err != nil {
		return fmt.Errorf("failed to seek: %w", err)
	}

	n, err := f.Write(data)
	if err != nil {
		return fmt.Errorf("failed to write chunk: %w", err)
	}

	rec.BytesReceived = cmd.Offset + int64(n)
	rec.UpdatedAt = time.Now().Unix()

	if err := m.store.UpdateTransfer(rec); err != nil {
		return fmt.Errorf("failed to update transfer: %w", err)
	}

	// Check if transfer is complete.
	if rec.BytesReceived >= rec.TotalSize {
		return m.finalizeTransfer(rec)
	}

	m.emitProgress(rec)
	return m.sendChunkAck(rec)
}

func (m *Manager) finalizeTransfer(rec storage.TransferRecord) error {
	hash, err := hashFile(rec.PartPath)
	if err != nil {
		rec.Status = StatusFailed
		rec.Error = "failed to verify hash: " + err.Error()
		rec.UpdatedAt = time.Now().Unix()
		_ = m.store.UpdateTransfer(rec)
		return m.sendError(rec, rec.Error)
	}

	if hash != rec.SHA256 {
		rec.Status = StatusFailed
		rec.Error = fmt.Sprintf("SHA-256 mismatch: got %s, want %s", hash, rec.SHA256)
		rec.UpdatedAt = time.Now().Unix()
		_ = m.store.UpdateTransfer(rec)
		_ = os.Remove(rec.PartPath)
		return m.sendError(rec, rec.Error)
	}

	if err := os.Rename(rec.PartPath, rec.DestPath); err != nil {
		rec.Status = StatusFailed
		rec.Error = "failed to rename: " + err.Error()
		rec.UpdatedAt = time.Now().Unix()
		_ = m.store.UpdateTransfer(rec)
		return fmt.Errorf("rename part→dest: %w", err)
	}

	rec.Status = StatusCompleted
	rec.UpdatedAt = time.Now().Unix()
	rec.Error = ""
	if err := m.store.UpdateTransfer(rec); err != nil {
		m.log.Error("failed to mark transfer completed", "id", rec.ID, "error", err)
	}

	m.fileLocks.Delete(rec.PartPath)
	m.lastBroadcast.Delete(rec.ID)

	client, ok := m.clients.GetClient(rec.ClientID)
	if ok {
		_ = client.SendEnvelope("transfer_completed", "", map[string]any{
			"transfer_id": rec.ID,
		})
	}

	if m.broadcast != nil {
		m.broadcast(map[string]any{
			"event":       "transfer_completed",
			"client_id":   rec.ClientID,
			"transfer_id": rec.ID,
			"source_path": rec.SourcePath,
			"dest_path":   rec.DestPath,
			"total_size":  rec.TotalSize,
		})
	}

	m.log.Info("transfer completed", "id", rec.ID, "dest", rec.DestPath)
	return nil
}

// HandleTransferError handles a transfer_error from the client.
func (m *Manager) HandleTransferError(cmd TransferErrorCommand) error {
	rec, err := m.store.GetTransfer(cmd.TransferID)
	if err != nil {
		return fmt.Errorf("transfer not found: %s", cmd.TransferID)
	}

	rec.Status = StatusFailed
	rec.Error = cmd.Error
	rec.UpdatedAt = time.Now().Unix()
	m.lastBroadcast.Delete(rec.ID)

	if m.broadcast != nil {
		m.broadcast(map[string]any{
			"event":       "transfer_failed",
			"client_id":   rec.ClientID,
			"transfer_id": rec.ID,
			"source_path": rec.SourcePath,
			"error":       cmd.Error,
		})
	}

	m.log.Error("transfer failed (client error)", "id", rec.ID, "error", cmd.Error)
	return m.store.UpdateTransfer(rec)
}

// CancelTransfer cancels an active transfer.
func (m *Manager) CancelTransfer(transferID string) error {
	rec, err := m.store.GetTransfer(transferID)
	if err != nil {
		return fmt.Errorf("transfer not found: %s", transferID)
	}

	if rec.Status == StatusCompleted || rec.Status == StatusCancelled {
		return fmt.Errorf("transfer already %s", rec.Status)
	}

	_ = m.sendCancel(rec, "cancelled by operator")

	rec.Status = StatusCancelled
	rec.Error = "cancelled by operator"
	rec.UpdatedAt = time.Now().Unix()
	return m.store.UpdateTransfer(rec)
}

// ResumeClientTransfers re-requests interrupted transfers when a client reconnects.
func (m *Manager) ResumeClientTransfers(clientID string) {
	active, err := m.store.GetActiveTransfersForClient(clientID)
	if err != nil {
		m.log.Error("failed to load active transfers", "client", clientID, "error", err)
		return
	}

	client, ok := m.clients.GetClient(clientID)
	if !ok {
		return
	}

	for _, rec := range active {
		if rec.Status == StatusPending || rec.Status == StatusInProgress || rec.Status == StatusInterrupted {
			rec.Status = StatusResuming
			rec.UpdatedAt = time.Now().Unix()
			_ = m.store.UpdateTransfer(rec)

			_ = client.SendEnvelope("request_file", "", map[string]any{
				"transfer_id": rec.ID,
				"source_path": rec.SourcePath,
				"chunk_size":  rec.ChunkSize,
			})
			m.log.Info("resuming transfer", "id", rec.ID, "client", clientID)
		}
	}
}

// GetTransfer returns a single transfer record.
func (m *Manager) GetTransfer(id string) (storage.TransferRecord, error) {
	return m.store.GetTransfer(id)
}

// ListTransfers returns recent transfers.
func (m *Manager) ListTransfers(limit, offset int) ([]storage.TransferRecord, error) {
	return m.store.ListTransfers(limit, offset)
}

// ── Helpers ──────────────────────────────────────────────────────────

func (m *Manager) validateDestPath(dest string) (string, error) {
	baseDir, err := filepath.Abs(m.cfg.TransferDir)
	if err != nil {
		return "", fmt.Errorf("invalid transfer dir: %w", err)
	}

	full := filepath.Join(baseDir, filepath.Clean("/"+dest))
	if !strings.HasPrefix(full, baseDir+string(filepath.Separator)) && full != baseDir {
		return "", fmt.Errorf("path traversal attempt: %s", dest)
	}
	return full, nil
}

func (m *Manager) sendChunkAck(rec storage.TransferRecord) error {
	client, ok := m.clients.GetClient(rec.ClientID)
	if !ok {
		return fmt.Errorf("client disconnected: %s", rec.ClientID)
	}
	return client.SendEnvelope("chunk_ack", "", map[string]any{
		"transfer_id": rec.ID,
		"offset":      rec.BytesReceived,
	})
}

func (m *Manager) sendCancel(rec storage.TransferRecord, reason string) error {
	client, ok := m.clients.GetClient(rec.ClientID)
	if !ok {
		return nil
	}
	return client.SendEnvelope("transfer_cancel", "", map[string]any{
		"transfer_id": rec.ID,
		"reason":      reason,
	})
}

func (m *Manager) sendError(rec storage.TransferRecord, msg string) error {
	client, ok := m.clients.GetClient(rec.ClientID)
	if !ok {
		return nil
	}
	return client.SendEnvelope("transfer_error", "", map[string]any{
		"transfer_id": rec.ID,
		"error":       msg,
	})
}

func generateTransferID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
