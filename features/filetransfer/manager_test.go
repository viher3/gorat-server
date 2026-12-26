package filetransfer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"log/slog"

	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
	"github.com/viher3/gorat-server/storage"
)

// memStore is a minimal in-memory Store for testing.
type memStore struct {
	transfers map[string]storage.TransferRecord
	clients   []storage.ClientRecord
}

func newMemStore() *memStore {
	return &memStore{transfers: make(map[string]storage.TransferRecord)}
}

func (m *memStore) CreateTransfer(t storage.TransferRecord) error {
	m.transfers[t.ID] = t
	return nil
}
func (m *memStore) UpdateTransfer(t storage.TransferRecord) error {
	m.transfers[t.ID] = t
	return nil
}
func (m *memStore) GetTransfer(id string) (storage.TransferRecord, error) {
	t, ok := m.transfers[id]
	if !ok {
		return storage.TransferRecord{}, os.ErrNotExist
	}
	return t, nil
}
func (m *memStore) GetActiveTransfersForClient(clientID string) ([]storage.TransferRecord, error) {
	var out []storage.TransferRecord
	for _, t := range m.transfers {
		if t.ClientID == clientID && (t.Status == StatusPending || t.Status == StatusInProgress || t.Status == StatusInterrupted || t.Status == StatusResuming) {
			out = append(out, t)
		}
	}
	return out, nil
}
func (m *memStore) ListTransfers(limit, offset int) ([]storage.TransferRecord, error) {
	var out []storage.TransferRecord
	for _, t := range m.transfers {
		out = append(out, t)
	}
	return out, nil
}
func (m *memStore) UpsertClient(c storage.ClientRecord) error      { return nil }
func (m *memStore) ListKnownClients() ([]storage.ClientRecord, error) {
	return m.clients, nil
}
func (m *memStore) LogCommand(e storage.LogEntry) error              { return nil }
func (m *memStore) RenameClient(id, name string) error               { return nil }
func (m *memStore) DeleteClient(id string) error                     { return nil }
func (m *memStore) GetCommandLog(cid string, l, o int) ([]storage.LogEntry, error) {
	return nil, nil
}
func (m *memStore) Close() error { return nil }

func setupManager(t *testing.T) (*Manager, *memStore, string) {
	t.Helper()
	dir := t.TempDir()
	store := newMemStore()
	clients := network.NewClients()
	c := clientmodel.NewClient("test-client", "test", "127.0.0.1", "")
	clients.AddClient("test-client", c)
	// Drain outbound so sends don't block.
	go func() {
		for range c.Outbound() {
		}
	}()

	mgr := NewManager(store, clients, TransferConfig{
		TransferDir: dir,
		MaxFileSize: 10 * 1024 * 1024,
		ChunkSize:   1024,
	}, slog.Default())

	return mgr, store, dir
}

func TestPathTraversalSafelyResolved(t *testing.T) {
	mgr, store, dir := setupManager(t)

	// "../../../etc/shadow" should be safely resolved under the transfer dir,
	// not escape to the actual filesystem root.
	id, err := mgr.RequestTransfer("test-client", "/etc/passwd", "../../../etc/shadow")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rec, _ := store.GetTransfer(id)
	expected := filepath.Join(dir, "etc", "shadow")
	if rec.DestPath != expected {
		t.Fatalf("expected dest=%s, got %s", expected, rec.DestPath)
	}
}

func TestMaxFileSizeEnforced(t *testing.T) {
	mgr, store, _ := setupManager(t)

	// Manually create a transfer to test metadata handling.
	rec := storage.TransferRecord{
		ID:        "test-transfer-1",
		ClientID:  "test-client",
		Status:    StatusPending,
		ChunkSize: 1024,
		CreatedAt: time.Now().Unix(),
		UpdatedAt: time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	err := mgr.HandleMetadata(FileMetadataCommand{
		TransferID: "test-transfer-1",
		Size:       100 * 1024 * 1024, // 100MB > 10MB limit
		SHA256:     "abc",
		ModTime:    time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	updated, _ := store.GetTransfer("test-transfer-1")
	if updated.Status != StatusFailed {
		t.Fatalf("expected FAILED status, got %s", updated.Status)
	}
	if updated.Error == "" {
		t.Fatal("expected error message, got empty")
	}
}

func TestResumePicksCorrectOffset(t *testing.T) {
	mgr, store, dir := setupManager(t)

	partPath := filepath.Join(dir, "resume-test.txt.part")
	// Write 500 bytes of partial data.
	if err := os.WriteFile(partPath, make([]byte, 500), 0644); err != nil {
		t.Fatal(err)
	}

	rec := storage.TransferRecord{
		ID:            "resume-1",
		ClientID:      "test-client",
		Status:        StatusInterrupted,
		TotalSize:     1000,
		BytesReceived: 500,
		SHA256:        "deadbeef",
		ChunkSize:     1024,
		PartPath:      partPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	err := mgr.HandleMetadata(FileMetadataCommand{
		TransferID: "resume-1",
		Size:       1000,
		SHA256:     "deadbeef",
		ModTime:    time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	updated, _ := store.GetTransfer("resume-1")
	if updated.Status != StatusInProgress {
		t.Fatalf("expected IN_PROGRESS, got %s", updated.Status)
	}
	if updated.BytesReceived != 500 {
		t.Fatalf("expected bytes_received=500, got %d", updated.BytesReceived)
	}
}

func TestFileChangedDuringResume(t *testing.T) {
	mgr, store, dir := setupManager(t)

	partPath := filepath.Join(dir, "changed-test.txt.part")
	if err := os.WriteFile(partPath, make([]byte, 500), 0644); err != nil {
		t.Fatal(err)
	}

	rec := storage.TransferRecord{
		ID:            "changed-1",
		ClientID:      "test-client",
		Status:        StatusInterrupted,
		TotalSize:     1000,
		BytesReceived: 500,
		SHA256:        "original-hash",
		ChunkSize:     1024,
		PartPath:      partPath,
		CreatedAt:     time.Now().Unix(),
		UpdatedAt:     time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	// File changed: different SHA-256.
	err := mgr.HandleMetadata(FileMetadataCommand{
		TransferID: "changed-1",
		Size:       1000,
		SHA256:     "different-hash",
		ModTime:    time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	updated, _ := store.GetTransfer("changed-1")
	if updated.BytesReceived != 0 {
		t.Fatalf("expected bytes_received=0 after file change, got %d", updated.BytesReceived)
	}
	// Part file should have been removed.
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatal("expected part file to be removed after file change")
	}
}

func TestRequestTransferCreatesRecord(t *testing.T) {
	mgr, store, _ := setupManager(t)

	id, err := mgr.RequestTransfer("test-client", "/tmp/test.txt", "subdir/test.txt")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id == "" {
		t.Fatal("expected non-empty transfer ID")
	}

	rec, err := store.GetTransfer(id)
	if err != nil {
		t.Fatalf("transfer not found: %v", err)
	}
	if rec.Status != StatusPending {
		t.Fatalf("expected PENDING, got %s", rec.Status)
	}
}

func TestCancelTransfer(t *testing.T) {
	mgr, store, _ := setupManager(t)

	rec := storage.TransferRecord{
		ID:        "cancel-1",
		ClientID:  "test-client",
		Status:    StatusInProgress,
		CreatedAt: time.Now().Unix(),
		UpdatedAt: time.Now().Unix(),
	}
	_ = store.CreateTransfer(rec)

	if err := mgr.CancelTransfer("cancel-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	updated, _ := store.GetTransfer("cancel-1")
	if updated.Status != StatusCancelled {
		t.Fatalf("expected CANCELLED, got %s", updated.Status)
	}
}

func TestDestinationAlreadyExists(t *testing.T) {
	mgr, _, dir := setupManager(t)

	existing := filepath.Join(dir, "existing.txt")
	if err := os.WriteFile(existing, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := mgr.RequestTransfer("test-client", "/tmp/src.txt", "existing.txt")
	if err == nil {
		t.Fatal("expected error for existing destination")
	}
}
