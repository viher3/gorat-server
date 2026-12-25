package network

import (
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// Client represents a connected TCP agent.
type Client struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	PublicIP    string `json:"public_ip"`
	PrivateIP   string `json:"private_ip"`
	IsConnected bool   `json:"is_connected"`
	LastSeen    int64  `json:"last_seen"`

	outbound chan []byte
	done     chan struct{}
	once     sync.Once
}

func NewClient(id, name, publicIP, privateIP string) *Client {
	return &Client{
		ID:          id,
		Name:        name,
		PublicIP:    publicIP,
		PrivateIP:   privateIP,
		IsConnected: true,
		LastSeen:    time.Now().Unix(),
		outbound:    make(chan []byte, 256),
		done:        make(chan struct{}),
	}
}

// Info returns a snapshot suitable for JSON serialisation to the web panel.
func (c *Client) Info() map[string]any {
	return map[string]any{
		"id":           c.ID,
		"name":         c.Name,
		"hostname":     c.Hostname,
		"os":           c.OS,
		"public_ip":    c.PublicIP,
		"private_ip":   c.PrivateIP,
		"is_connected": c.CheckIsConnected(),
		"last_seen":    c.LastSeen,
	}
}

func (c *Client) CheckIsConnected() bool {
	return c.IsConnected && c.LastSeen != 0 && time.Since(time.Unix(c.LastSeen, 0)) < 10*time.Minute
}

func (c *Client) Disconnected() {
	c.IsConnected = false
}

func (c *Client) Connected() {
	c.IsConnected = true
	c.LastSeen = time.Now().Unix()
}

// Send enqueues a raw message for delivery over the client's TCP connection.
func (c *Client) Send(msg []byte) error {
	select {
	case c.outbound <- msg:
		return nil
	case <-c.done:
		return errors.New("client connection closed")
	default:
		return errors.New("client outbound buffer full")
	}
}

// SendEnvelope marshals an action+payload envelope and enqueues it.
func (c *Client) SendEnvelope(action string, requestID string, payload any) error {
	env := struct {
		Action    string `json:"action"`
		RequestID string `json:"request_id,omitempty"`
		Payload   any    `json:"payload"`
	}{Action: action, RequestID: requestID, Payload: payload}
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.Send(data)
}

// Outbound returns the channel from which the writer goroutine reads.
func (c *Client) Outbound() <-chan []byte {
	return c.outbound
}

// Done returns a channel that is closed when the client is shut down.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Reconnect replaces the internal channels so a new TCP connection can
// drive this client while keeping the same identity and map entry.
// The old connection's read/write goroutines will notice the closed
// done channel and exit.
func (c *Client) Reconnect() {
	c.once.Do(func() { close(c.done) })

	c.outbound = make(chan []byte, 256)
	c.done = make(chan struct{})
	c.once = sync.Once{}
	c.IsConnected = true
	c.LastSeen = time.Now().Unix()
}

// Close shuts down the client's outbound path.
func (c *Client) Close() {
	c.once.Do(func() {
		close(c.done)
		c.IsConnected = false
	})
}
