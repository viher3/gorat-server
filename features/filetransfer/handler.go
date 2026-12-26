package filetransfer

import (
	"context"
	"encoding/base64"
	"fmt"
)

type Handler struct {
	manager *Manager
}

func NewHandler(manager *Manager) *Handler {
	return &Handler{manager: manager}
}

func (h *Handler) HandleFileMetadata(_ context.Context, cmd FileMetadataCommand) (any, error) {
	if err := h.manager.HandleMetadata(cmd); err != nil {
		return nil, fmt.Errorf("handle metadata: %w", err)
	}
	return nil, nil
}

func (h *Handler) HandleTransferChunk(_ context.Context, cmd TransferChunkCommand) (any, error) {
	data, err := base64.StdEncoding.DecodeString(cmd.Data)
	if err != nil {
		return nil, fmt.Errorf("invalid base64 chunk data: %w", err)
	}
	if err := h.manager.HandleChunk(cmd, data); err != nil {
		return nil, fmt.Errorf("handle chunk: %w", err)
	}
	return nil, nil
}

func (h *Handler) HandleTransferError(_ context.Context, cmd TransferErrorCommand) (any, error) {
	if err := h.manager.HandleTransferError(cmd); err != nil {
		return nil, fmt.Errorf("handle transfer error: %w", err)
	}
	return nil, nil
}
