// Package storage persists client metadata and command logs across
// server restarts.
package storage

// Store is the persistence interface.  Implementations must be safe
// for concurrent use.
type Store interface {
	// UpsertClient inserts a new client or updates an existing one.
	// first_seen is preserved on update.
	UpsertClient(c ClientRecord) error

	// ListKnownClients returns every client ever seen, ordered by
	// last_seen descending.
	ListKnownClients() ([]ClientRecord, error)

	// LogCommand persists a single sent or received command.
	LogCommand(entry LogEntry) error

	// RenameClient updates the display name of a client.
	RenameClient(id, newName string) error

	// DeleteClient removes a client and all its command log history.
	DeleteClient(id string) error

	// ClearCommandLog deletes all command log entries for a client.
	ClearCommandLog(clientID string) error

	// GetCommandLog returns the last `limit` entries for a client,
	// in chronological order (oldest first), skipping `offset`.
	GetCommandLog(clientID string, limit, offset int) ([]LogEntry, error)

	// CreateTransfer inserts a new file transfer record.
	CreateTransfer(t TransferRecord) error

	// UpdateTransfer updates an existing file transfer record.
	UpdateTransfer(t TransferRecord) error

	// GetTransfer returns a single transfer by ID.
	GetTransfer(id string) (TransferRecord, error)

	// GetActiveTransfersForClient returns transfers in a resumable state
	// (PENDING, IN_PROGRESS, INTERRUPTED, RESUMING) for the given client.
	GetActiveTransfersForClient(clientID string) ([]TransferRecord, error)

	// ListTransfers returns transfers ordered by updated_at descending.
	ListTransfers(limit, offset int) ([]TransferRecord, error)

	Close() error
}

// ClientRecord is a row in the clients table.
type ClientRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	OS        string `json:"os"`
	PublicIP  string `json:"public_ip"`
	PrivateIP string `json:"private_ip"`
	FirstSeen int64  `json:"first_seen"`
	LastSeen  int64  `json:"last_seen"`
}

// LogEntry is a row in the command_log table.
type LogEntry struct {
	ID        int64  `json:"id"`
	ClientID  string `json:"client_id"`
	RequestID string `json:"request_id"`
	Direction string `json:"direction"` // "sent" | "received"
	Payload   string `json:"payload"`   // raw JSON
	CreatedAt int64  `json:"created_at"`
}

// TransferRecord is a row in the file_transfers table.
type TransferRecord struct {
	ID            string `json:"id"`
	ClientID      string `json:"client_id"`
	SourcePath    string `json:"source_path"`
	DestPath      string `json:"dest_path"`
	Status        string `json:"status"`
	TotalSize     int64  `json:"total_size"`
	BytesReceived int64  `json:"bytes_received"`
	SHA256        string `json:"sha256"`
	FileModTime   int64  `json:"file_mod_time"`
	ChunkSize     int    `json:"chunk_size"`
	PartPath      string `json:"part_path"`
	Error         string `json:"error"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}
