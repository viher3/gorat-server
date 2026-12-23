package ping

import (
	"context"

	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
)

type Handler struct {
	clients *network.Clients
}

func NewHandler(clients *network.Clients) *Handler {
	return &Handler{clients: clients}
}

func (h *Handler) Handle(ctx context.Context, cmd Command) (any, error) {
	client, created := h.clients.GetOrCreate(cmd.ClientID, func() *clientmodel.Client {
		return clientmodel.NewClient(cmd.ClientID, cmd.ClientID, "", "")
	})
	if !created {
		client.Connected()
	}

	// Update extended info if the agent provides it.
	if cmd.Hostname != "" {
		client.Hostname = cmd.Hostname
	}
	if cmd.OS != "" {
		client.OS = cmd.OS
	}

	return nil, nil
}
