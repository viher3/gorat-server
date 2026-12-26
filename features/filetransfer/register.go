package filetransfer

import (
	"encoding/json"
	"log/slog"

	"github.com/viher3/gorat-server/network"
	"github.com/viher3/gorat-server/shared/commandbus"
	"github.com/viher3/gorat-server/shared/message"
	"github.com/viher3/gorat-server/storage"
)

// Register wires the file transfer use cases into the command bus and
// message router. It returns the Manager so it can be used by the panel hub.
func Register(bus *commandbus.Bus, router *message.Router, clients *network.Clients, store storage.Store, cfg TransferConfig, log *slog.Logger) *Manager {
	mgr := NewManager(store, clients, cfg, log)
	h := NewHandler(mgr)

	commandbus.RegisterHandler(bus, h.HandleFileMetadata)
	commandbus.RegisterHandler(bus, h.HandleTransferChunk)
	commandbus.RegisterHandler(bus, h.HandleTransferError)

	router.Register("file_metadata", func(payload json.RawMessage) (commandbus.Command, error) {
		var cmd FileMetadataCommand
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return nil, err
		}
		return cmd, nil
	})

	router.Register("transfer_chunk", func(payload json.RawMessage) (commandbus.Command, error) {
		var cmd TransferChunkCommand
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return nil, err
		}
		return cmd, nil
	})

	router.Register("transfer_error", func(payload json.RawMessage) (commandbus.Command, error) {
		var cmd TransferErrorCommand
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return nil, err
		}
		return cmd, nil
	})

	return mgr
}
