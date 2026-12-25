package config

import (
	"flag"
	"fmt"
)

type Config struct {
	ServerMode string
	Hostname   string
	Port       string
	PanelPort  string
	PanelToken string // empty = no auth
	DBPath     string // empty = no persistence
	TLSCert      string // empty = plain TCP/HTTP
	TLSKey       string
	PanelTLSCert string // empty = plain HTTP for panel
	PanelTLSKey  string
	Version    string
}

const AppVersion = "0.0.3"

func NewConfig() *Config {
	hostname := flag.String("ip", "0.0.0.0", "IP address to bind the server")
	port := flag.String("port", "8000", "Port to bind the server")
	serverMode := flag.String("mode", "socket", "Server mode (socket)")
	panelPort := flag.String("panel-port", "8080", "Port for the web panel")
	panelToken := flag.String("panel-token", "", "Bearer token for panel auth (empty = no auth)")
	dbPath := flag.String("db", "gorat.db", "Path to SQLite database (empty = no persistence)")
	tlsCert := flag.String("tls-cert", "", "Path to TLS certificate for agent socket (empty = no TLS)")
	tlsKey := flag.String("tls-key", "", "Path to TLS private key for agent socket (empty = no TLS)")
	panelTLSCert := flag.String("panel-tls-cert", "", "Path to TLS certificate for web panel (empty = plain HTTP)")
	panelTLSKey := flag.String("panel-tls-key", "", "Path to TLS private key for web panel (empty = plain HTTP)")

	flag.Parse()

	return &Config{
		Hostname:   *hostname,
		Port:       *port,
		Version:    AppVersion,
		ServerMode: *serverMode,
		PanelPort:  *panelPort,
		PanelToken: *panelToken,
		DBPath:     *dbPath,
		TLSCert:      *tlsCert,
		TLSKey:       *tlsKey,
		PanelTLSCert: *panelTLSCert,
		PanelTLSKey:  *panelTLSKey,
	}
}

func (c *Config) GetFullServerAddress() string {
	return fmt.Sprintf("%s:%s", c.Hostname, c.Port)
}
