package download

// Command is decoded from "download" responses sent by the client.
type Command struct {
	ClientID string `json:"client_id"`
	Path     string `json:"path"`
	Content  string `json:"content"` // base64-encoded file data
	Size     int64  `json:"size"`
	Error    string `json:"error,omitempty"`
}
