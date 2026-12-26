package filetransfer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"log/slog"

	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
	"github.com/viher3/gorat-server/storage"
)

func setupHandlerTest(t *testing.T) (*Handler, *memStore, string, *clientmodel.Client) {
	t.Helper()
	dir := t.TempDir()
	store := newMemStore()
	clients := network.NewClients()
	c := clientmodel.NewClient("test-client", "test", "127.0.0.1", "")
	clients.AddClient("test-client", c)
	go func() {
		for range c.Outbound() {
		}
	}()

	mgr := NewManager(store, clients, TransferConfig{
		TransferDir: dir,
		MaxFileSize: 10 * 1024 * 1024,
		ChunkSize:   1024,
	}, slog.Default())
	h := NewHandler(mgr)
	return h, store, dir, c
}

func TestChunkWrittenAndAcked(t *testing.T) {
	h, store, dir, _ := setupHandlerTest(t)

	partPath := filepath.Join(dir, "test.bin.part")
	destPath := filepath.Join(dir, "test.bin")

	rec := storage.TransferRecord{
		ID:            "chunk-test-1",
		ClientID:      "test-client",
		Status:        StatusInProgress,
		TotalSize:     2048,
		BytesReceived: 0,
		SHA256:        "placeholder",
		ChunkSize:     1024,
		PartPath:      partPath,
		DestPath:      destPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i % 256)
	}

	_, err := h.HandleTransferChunk(nil, TransferChunkCommand{
		ClientID:   "test-client",
		TransferID: "chunk-test-1",
		Offset:     0,
		Size:       1024,
		Data:       base64.StdEncoding.EncodeToString(data),
		Index:      0,
	})
	if err != nil {
		t.Fatalf("handle chunk: %v", err)
	}

	updated, _ := store.GetTransfer("chunk-test-1")
	if updated.BytesReceived != 1024 {
		t.Fatalf("expected 1024 bytes received, got %d", updated.BytesReceived)
	}
	if updated.Status != StatusInProgress {
		t.Fatalf("expected IN_PROGRESS, got %s", updated.Status)
	}

	// Verify part file contents.
	content, err := os.ReadFile(partPath)
	if err != nil {
		t.Fatalf("read part file: %v", err)
	}
	if len(content) != 1024 {
		t.Fatalf("expected 1024 bytes in part file, got %d", len(content))
	}
}

func TestDuplicateChunkIdempotent(t *testing.T) {
	h, store, dir, _ := setupHandlerTest(t)

	partPath := filepath.Join(dir, "dup.bin.part")
	destPath := filepath.Join(dir, "dup.bin")

	rec := storage.TransferRecord{
		ID:            "dup-test",
		ClientID:      "test-client",
		Status:        StatusInProgress,
		TotalSize:     2048,
		BytesReceived: 1024,
		SHA256:        "placeholder",
		ChunkSize:     1024,
		PartPath:      partPath,
		DestPath:      destPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)
	_ = os.WriteFile(partPath, make([]byte, 1024), 0644)

	// Send chunk at offset 0 (already received).
	_, err := h.HandleTransferChunk(nil, TransferChunkCommand{
		TransferID: "dup-test",
		Offset:     0,
		Size:       1024,
		Data:       base64.StdEncoding.EncodeToString(make([]byte, 1024)),
		Index:      0,
	})
	if err != nil {
		t.Fatalf("duplicate chunk should succeed: %v", err)
	}

	updated, _ := store.GetTransfer("dup-test")
	if updated.BytesReceived != 1024 {
		t.Fatalf("bytes_received should not change for duplicate chunk, got %d", updated.BytesReceived)
	}
}

func TestTransferCompletesWithSHA256Verification(t *testing.T) {
	h, store, dir, _ := setupHandlerTest(t)

	partPath := filepath.Join(dir, "complete.bin.part")
	destPath := filepath.Join(dir, "complete.bin")

	// Create test data and compute its hash.
	testData := []byte("hello world, this is a test file for transfer")
	hash := sha256.Sum256(testData)
	hashHex := hex.EncodeToString(hash[:])

	rec := storage.TransferRecord{
		ID:            "complete-test",
		ClientID:      "test-client",
		Status:        StatusInProgress,
		TotalSize:     int64(len(testData)),
		BytesReceived: 0,
		SHA256:        hashHex,
		ChunkSize:     len(testData),
		PartPath:      partPath,
		DestPath:      destPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	_, err := h.HandleTransferChunk(nil, TransferChunkCommand{
		TransferID: "complete-test",
		Offset:     0,
		Size:       len(testData),
		Data:       base64.StdEncoding.EncodeToString(testData),
		Index:      0,
	})
	if err != nil {
		t.Fatalf("handle final chunk: %v", err)
	}

	updated, _ := store.GetTransfer("complete-test")
	if updated.Status != StatusCompleted {
		t.Fatalf("expected COMPLETED, got %s (error: %s)", updated.Status, updated.Error)
	}

	// Verify final file exists and part file removed.
	finalContent, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if string(finalContent) != string(testData) {
		t.Fatal("final file content mismatch")
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatal("part file should be removed after completion")
	}
}

func TestSHA256MismatchFails(t *testing.T) {
	h, store, dir, _ := setupHandlerTest(t)

	partPath := filepath.Join(dir, "mismatch.bin.part")
	destPath := filepath.Join(dir, "mismatch.bin")

	testData := []byte("actual data")

	rec := storage.TransferRecord{
		ID:            "mismatch-test",
		ClientID:      "test-client",
		Status:        StatusInProgress,
		TotalSize:     int64(len(testData)),
		BytesReceived: 0,
		SHA256:        "0000000000000000000000000000000000000000000000000000000000000000",
		ChunkSize:     len(testData),
		PartPath:      partPath,
		DestPath:      destPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	_, err := h.HandleTransferChunk(nil, TransferChunkCommand{
		TransferID: "mismatch-test",
		Offset:     0,
		Size:       len(testData),
		Data:       base64.StdEncoding.EncodeToString(testData),
		Index:      0,
	})
	if err != nil {
		t.Fatalf("handle chunk should not return error: %v", err)
	}

	updated, _ := store.GetTransfer("mismatch-test")
	if updated.Status != StatusFailed {
		t.Fatalf("expected FAILED for SHA-256 mismatch, got %s", updated.Status)
	}
}

func TestWrongOffsetRejected(t *testing.T) {
	h, store, dir, _ := setupHandlerTest(t)

	partPath := filepath.Join(dir, "offset.bin.part")
	destPath := filepath.Join(dir, "offset.bin")

	rec := storage.TransferRecord{
		ID:            "offset-test",
		ClientID:      "test-client",
		Status:        StatusInProgress,
		TotalSize:     2048,
		BytesReceived: 0,
		SHA256:        "placeholder",
		ChunkSize:     1024,
		PartPath:      partPath,
		DestPath:      destPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	_, err := h.HandleTransferChunk(nil, TransferChunkCommand{
		TransferID: "offset-test",
		Offset:     512, // Wrong — expected 0.
		Size:       1024,
		Data:       base64.StdEncoding.EncodeToString(make([]byte, 1024)),
		Index:      0,
	})
	if err == nil {
		t.Fatal("expected error for wrong offset")
	}
}
