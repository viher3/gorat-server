package download

import (
	"encoding/json"
	"log/slog"

	"github.com/viher3/gorat-server/shared/commandbus"
	"github.com/viher3/gorat-server/shared/message"
)

// Register wires the download handler into the command bus and message router.
func Register(bus *commandbus.Bus, router *message.Router, transferDir string, maxFileSize int64, log *slog.Logger, broadcast Broadcaster) {
	h := NewHandler(transferDir, maxFileSize, log, broadcast)

	commandbus.RegisterHandler(bus, h.Handle)

	router.Register("download", func(payload json.RawMessage) (commandbus.Command, error) {
		var cmd Command
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return nil, err
		}
		return cmd, nil
	})
}
