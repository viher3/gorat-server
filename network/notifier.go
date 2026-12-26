package network

import clientmodel "github.com/viher3/gorat-server/network/model"

// Notifier receives events from the TCP socket layer so that other
// subsystems (e.g. the web panel) can react in real time.
type Notifier interface {
	ClientConnected(clientID string, client *clientmodel.Client)
	ClientDisconnected(clientID string)
	ClientReconnected(clientID string, client *clientmodel.Client)
	ClientMessage(clientID string, raw []byte)
}

// NopNotifier is a no-op implementation used when no panel is active.
type NopNotifier struct{}

func (NopNotifier) ClientConnected(string, *clientmodel.Client)   {}
func (NopNotifier) ClientDisconnected(string)                     {}
func (NopNotifier) ClientReconnected(string, *clientmodel.Client) {}
func (NopNotifier) ClientMessage(string, []byte)                  {}
