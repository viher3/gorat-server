package socket

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"

	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
	"github.com/viher3/gorat-server/shared/commandbus"
	"github.com/viher3/gorat-server/shared/message"
)

// StartServer listens for TCP connections from agents.
// It stops accepting when ctx is cancelled and closes every active connection.
// When tlsCfg is non-nil the listener requires TLS.
func StartServer(ctx context.Context, address string, log *slog.Logger, bus *commandbus.Bus, router *message.Router, clients *network.Clients, notifier network.Notifier, tlsCfg *tls.Config) error {
	var listener net.Listener
	var err error
	if tlsCfg != nil {
		listener, err = tls.Listen("tcp", address, tlsCfg)
	} else {
		listener, err = net.Listen("tcp", address)
	}
	if err != nil {
		return err
	}
	defer listener.Close()

	// Close the listener on shutdown so Accept returns immediately.
	go func() {
		<-ctx.Done()
		listener.Close()
	}()

	log.Info("socket server listening", "address", address)

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				log.Info("socket server shutting down")
				// Close every still-registered client.
				for id, c := range clients.GetAllClients() {
					c.Close()
					clients.RemoveClient(id)
				}
				return nil
			}
			log.Error("accept error", "error", err)
			continue
		}
		go handleConnection(ctx, conn, log, bus, router, clients, notifier)
	}
}

func handleConnection(ctx context.Context, conn net.Conn, log *slog.Logger, bus *commandbus.Bus, router *message.Router, clients *network.Clients, notifier network.Notifier) {
	defer conn.Close()

	connLog := log.With("remote_addr", conn.RemoteAddr().String())
	connLog.Info("TCP connection accepted")

	// Close the TCP connection when the server shuts down so the read
	// loop unblocks.
	connDone := make(chan struct{})
	defer close(connDone)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-connDone:
		}
	}()

	var clientID string
	var client *clientmodel.Client

	defer func() {
		if client != nil {
			client.Close()
			if notifier != nil {
				notifier.ClientDisconnected(clientID)
			}
			connLog.Info("client disconnected", "client_id", clientID)
		} else {
			connLog.Info("unidentified connection closed")
		}
	}()

	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return // graceful shutdown
			}
			if !errors.Is(err, io.EOF) {
				connLog.Error("read error", "error", err)
			}
			return
		}
		raw := strings.TrimSuffix(line, "\n")
		if raw == "" {
			continue
		}

		// Parse envelope.
		var envelope message.Envelope
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			connLog.Error("invalid JSON", "error", err)
			continue
		}

		// Extract client_id: envelope-level first, then payload (backward compat).
		cid := envelope.ClientID
		if cid == "" {
			var p struct {
				ClientID string `json:"client_id"`
			}
			_ = json.Unmarshal(envelope.Payload, &p)
			cid = p.ClientID
		}

		// Register or reconnect the client on the first identified message.
		if client == nil && cid != "" {
			clientID = cid

			reconnected := false
			if existing, exists := clients.GetClient(clientID); exists {
				existing.Reconnect()
				existing.PublicIP = conn.RemoteAddr().String()
				client = existing
				reconnected = true
			} else {
				client = clientmodel.NewClient(clientID, clientID, conn.RemoteAddr().String(), "")
				clients.AddClient(clientID, client)
			}
			go writeLoop(conn, client, connLog)

			connLog = connLog.With("client_id", clientID)
			connLog.Info("client registered")

			if notifier != nil {
				if reconnected {
					notifier.ClientReconnected(clientID, client)
				} else {
					notifier.ClientConnected(clientID, client)
				}
			}
		}

		if client != nil {
			client.Connected()
		}

		// Forward raw message to the web panel, but skip pings so
		// they don't flood the chat history.
		if notifier != nil && clientID != "" && envelope.Action != "ping" {
			notifier.ClientMessage(clientID, []byte(raw))
		}

		// Dispatch through the command bus.
		// Enrich payload with client_id so handlers always have it.
		dispatchRaw := []byte(raw)
		if clientID != "" {
			if enriched, err := injectClientID(dispatchRaw, clientID); err == nil {
				dispatchRaw = enriched
			}
		}
		cmd, err := router.Decode(dispatchRaw)
		if err != nil {
			connLog.Error("decode error", "error", err)
			continue
		}
		if _, err := bus.Dispatch(ctx, cmd); err != nil {
			connLog.Error("dispatch error", "error", err)
		}
	}
}

func injectClientID(raw []byte, clientID string) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	payloadRaw, ok := m["payload"]
	if !ok {
		return nil, errors.New("no payload")
	}
	var p map[string]any
	if err := json.Unmarshal(payloadRaw, &p); err != nil {
		return nil, err
	}
	p["client_id"] = clientID
	newPayload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	m["payload"] = newPayload
	return json.Marshal(m)
}

// writeLoop drains the client's outbound channel into the TCP connection.
func writeLoop(conn net.Conn, client *clientmodel.Client, log *slog.Logger) {
	for {
		select {
		case msg := <-client.Outbound():
			if _, err := conn.Write(append(msg, '\n')); err != nil {
				log.Error("write error", "error", err)
				return
			}
		case <-client.Done():
			return
		}
	}
}
