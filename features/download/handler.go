package download

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Broadcaster sends events to the web panel.
type Broadcaster func(v any)

type Handler struct {
	transferDir string
	maxFileSize int64
	log         *slog.Logger
	broadcast   Broadcaster
}

func NewHandler(transferDir string, maxFileSize int64, log *slog.Logger, broadcast Broadcaster) *Handler {
	return &Handler{
		transferDir: transferDir,
		maxFileSize: maxFileSize,
		log:         log,
		broadcast:   broadcast,
	}
}

func (h *Handler) Handle(_ context.Context, cmd Command) (any, error) {
	if cmd.Error != "" {
		h.log.Warn("download error from client",
			"client", cmd.ClientID, "path", cmd.Path, "error", cmd.Error)
		if h.broadcast != nil {
			h.broadcast(map[string]any{
				"event":     "download_error",
				"client_id": cmd.ClientID,
				"path":      cmd.Path,
				"error":     cmd.Error,
			})
		}
		return nil, nil
	}

	if cmd.Content == "" {
		return nil, nil
	}

	data, err := base64.StdEncoding.DecodeString(cmd.Content)
	if err != nil {
		return nil, fmt.Errorf("decode base64: %w", err)
	}

	if h.maxFileSize > 0 && int64(len(data)) > h.maxFileSize {
		return nil, fmt.Errorf("file too large: %d bytes (max %d)", len(data), h.maxFileSize)
	}

	destDir, err := h.clientDir(cmd.ClientID)
	if err != nil {
		return nil, err
	}

	filename := sanitizeFilename(cmd.Path)
	destPath := filepath.Join(destDir, filename)

	// Avoid overwriting existing files.
	destPath = uniquePath(destPath)

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return nil, fmt.Errorf("create directory: %w", err)
	}

	if err := os.WriteFile(destPath, data, 0644); err != nil {
		return nil, fmt.Errorf("write file: %w", err)
	}

	h.log.Info("download saved",
		"client", cmd.ClientID, "source", cmd.Path,
		"dest", destPath, "size", len(data))

	if h.broadcast != nil {
		h.broadcast(map[string]any{
			"event":     "download_saved",
			"client_id": cmd.ClientID,
			"source":    cmd.Path,
			"dest":      destPath,
			"size":      len(data),
		})
	}

	return nil, nil
}

func (h *Handler) clientDir(clientID string) (string, error) {
	baseDir, err := filepath.Abs(h.transferDir)
	if err != nil {
		return "", fmt.Errorf("invalid transfer dir: %w", err)
	}
	safe := filepath.Join(baseDir, filepath.Base(clientID))
	if !strings.HasPrefix(safe, baseDir) {
		return "", fmt.Errorf("invalid client ID for path: %s", clientID)
	}
	return safe, nil
}

func sanitizeFilename(path string) string {
	name := filepath.Base(path)
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return "downloaded_file"
	}
	return name
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	for i := 1; i < 10000; i++ {
		candidate := fmt.Sprintf("%s_%d%s", base, i, ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return path
}
