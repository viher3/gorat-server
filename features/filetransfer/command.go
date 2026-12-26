package filetransfer

// FileMetadataCommand is decoded from "file_metadata" messages sent by the client.
type FileMetadataCommand struct {
	ClientID    string `json:"client_id"`
	TransferID  string `json:"transfer_id"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ModTime     int64  `json:"mod_time"`
	Error       string `json:"error,omitempty"`
}

// TransferChunkCommand is decoded from "transfer_chunk" messages sent by the client.
type TransferChunkCommand struct {
	ClientID   string `json:"client_id"`
	TransferID string `json:"transfer_id"`
	Offset     int64  `json:"offset"`
	Size       int    `json:"size"`
	Data       string `json:"data"` // base64-encoded
	Index      int64  `json:"index"`
}

// TransferErrorCommand is decoded from "transfer_error" messages sent by the client.
type TransferErrorCommand struct {
	ClientID   string `json:"client_id"`
	TransferID string `json:"transfer_id"`
	Error      string `json:"error"`
}
