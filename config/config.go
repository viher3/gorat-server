package config

import (
	"flag"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	ServerMode   string `yaml:"mode"`
	Hostname     string `yaml:"ip"`
	Port         string `yaml:"port"`
	PanelPort    string `yaml:"panel_port"`
	PanelToken   string `yaml:"panel_token"`
	DBPath       string `yaml:"db"`
	TLSCert      string `yaml:"tls_cert"`
	TLSKey       string `yaml:"tls_key"`
	PanelTLSCert string `yaml:"panel_tls_cert"`
	PanelTLSKey  string `yaml:"panel_tls_key"`
	Version      string `yaml:"-"`
	TransferDir  string `yaml:"transfer_dir"`
	MaxFileSize  int64  `yaml:"max_file_size"`
	ChunkSize    int    `yaml:"chunk_size"`
}

const AppVersion = "0.0.3"
const configFile = "config.yml"

func NewConfig() *Config {
	if cfg, ok := loadFromYAML(); ok {
		return cfg
	}
	return loadFromFlags()
}

func loadFromYAML() (*Config, bool) {
	data, err := os.ReadFile(configFile)
	if err != nil {
		return nil, false
	}

	cfg := &Config{
		Hostname:    "0.0.0.0",
		Port:        "8000",
		ServerMode:  "socket",
		PanelPort:   "8080",
		DBPath:      "gorat.db",
		TransferDir: "./transfers",
		MaxFileSize: 1 << 30,
		ChunkSize:   65536,
		Version:     AppVersion,
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error parsing %s: %v\n", configFile, err)
		os.Exit(1)
	}

	return cfg, true
}

func loadFromFlags() *Config {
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
	transferDir := flag.String("transfer-dir", "./transfers", "Base directory for received file transfers")
	maxFileSize := flag.Int64("max-file-size", 1<<30, "Maximum file transfer size in bytes (default 1 GB)")
	chunkSize := flag.Int("chunk-size", 65536, "Default chunk size in bytes for file transfers")

	flag.Parse()

	return &Config{
		Hostname:     *hostname,
		Port:         *port,
		Version:      AppVersion,
		ServerMode:   *serverMode,
		PanelPort:    *panelPort,
		PanelToken:   *panelToken,
		DBPath:       *dbPath,
		TLSCert:      *tlsCert,
		TLSKey:       *tlsKey,
		PanelTLSCert: *panelTLSCert,
		PanelTLSKey:  *panelTLSKey,
		TransferDir:  *transferDir,
		MaxFileSize:  *maxFileSize,
		ChunkSize:    *chunkSize,
	}
}

func (c *Config) GetFullServerAddress() string {
	return fmt.Sprintf("%s:%s", c.Hostname, c.Port)
}
