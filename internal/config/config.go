package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Config holds the complete GoLiteSpeed server configuration.
type Config struct {
	Server      ServerConfig      `yaml:"server" json:"server"`
	PHP         PHPConfig         `yaml:"php" json:"php"`
	VHosts      []VHostConfig     `yaml:"vhosts" json:"vhosts"`
	Cache       CacheConfig       `yaml:"cache" json:"cache"`
	Compression CompressionConfig `yaml:"compression" json:"compression"`
	Security    SecurityConfig    `yaml:"security" json:"security"`
	Logging     LoggingConfig     `yaml:"logging" json:"logging"`
	Admin       AdminConfig       `yaml:"admin" json:"admin"`
}

type ServerConfig struct {
	Name      string          `yaml:"name" json:"name"`
	Listen    []string        `yaml:"listen" json:"listen"`
	Protocols ProtocolsConfig `yaml:"protocols" json:"protocols"`
	TLS       TLSConfig       `yaml:"tls" json:"tls"`
}

type ProtocolsConfig struct {
	HTTP1 bool `yaml:"http1" json:"http1"`
	HTTP2 bool `yaml:"http2" json:"http2"`
	HTTP3 bool `yaml:"http3" json:"http3"`
}

type TLSConfig struct {
	Enabled    bool          `yaml:"enabled" json:"enabled"`
	CertFile   string        `yaml:"cert_file" json:"cert_file"`
	KeyFile    string        `yaml:"key_file" json:"key_file"`
	HTTPSListen string       `yaml:"https_listen" json:"https_listen"`
	AutoSSL    AutoSSLConfig `yaml:"autossl" json:"autossl"`
}

type AutoSSLConfig struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Email    string `yaml:"email" json:"email"`
	CacheDir string `yaml:"cache_dir" json:"cache_dir"`
	Staging  bool   `yaml:"staging" json:"staging"`
}

type PHPConfig struct {
	Enabled        bool                  `yaml:"enabled" json:"enabled"`
	Handler        string                `yaml:"handler" json:"handler"`
	DefaultVersion string                `yaml:"default_version" json:"default_version"`
	TimeoutSeconds int                   `yaml:"timeout_seconds" json:"timeout_seconds"`
	PoolSize       int                   `yaml:"pool_size" json:"pool_size"`
	Versions       map[string]PHPVersion `yaml:"versions" json:"versions"`
}

type PHPVersion struct {
	Socket      string `yaml:"socket" json:"socket"`
	Binary      string `yaml:"binary" json:"binary"`
	Children    int    `yaml:"children" json:"children"`
	MaxIdleSecs int    `yaml:"max_idle_seconds" json:"max_idle_seconds"`
}

type ProxyRouteConfig struct {
	PathPrefix string `yaml:"path_prefix" json:"path_prefix"`
	Target     string `yaml:"target" json:"target"`
}

type VHostConfig struct {
	Domain      string             `yaml:"domain" json:"domain"`
	Aliases     []string           `yaml:"aliases" json:"aliases"`
	Root        string             `yaml:"root" json:"root"`
	PHPVersion  string             `yaml:"php_version" json:"php_version"`
	PHPSocket   string             `yaml:"php_socket" json:"php_socket"`
	IndexFiles  []string           `yaml:"index_files" json:"index_files"`
	ProxyRoutes []ProxyRouteConfig `yaml:"proxy_routes,omitempty" json:"proxy_routes,omitempty"`
	UID         uint32             `yaml:"uid" json:"uid"`
	GID         uint32             `yaml:"gid" json:"gid"`
	MemoryMB    int                `yaml:"memory_mb" json:"memory_mb"`
	CPUPercent  int                `yaml:"cpu_percent" json:"cpu_percent"`
	PIDsMax     int                `yaml:"pids_max" json:"pids_max"`
	Enabled     bool               `yaml:"enabled" json:"enabled"`
}

type SecurityConfig struct {
	AllowIPs       []string `yaml:"allow_ips" json:"allow_ips"`
	DenyIPs        []string `yaml:"deny_ips" json:"deny_ips"`
	RateLimitRPS   int      `yaml:"rate_limit_rps" json:"rate_limit_rps"`
	RateLimitBurst int      `yaml:"rate_limit_burst" json:"rate_limit_burst"`
}

type CacheConfig struct {
	Enabled    bool     `yaml:"enabled" json:"enabled"`
	Storage    string   `yaml:"storage" json:"storage"`
	Directory  string   `yaml:"directory" json:"directory"`
	MaxSize    string   `yaml:"max_size" json:"max_size"`
	TTLSeconds int      `yaml:"ttl_seconds" json:"ttl_seconds"`
	BypassCookies []string `yaml:"bypass_cookies" json:"bypass_cookies"`
}

type CompressionConfig struct {
	Gzip   bool `yaml:"gzip" json:"gzip"`
	Brotli bool `yaml:"brotli" json:"brotli"`
}

type LoggingConfig struct {
	Level     string `yaml:"level" json:"level"`
	AccessLog string `yaml:"access_log" json:"access_log"`
	ErrorLog  string `yaml:"error_log" json:"error_log"`
}

type AdminConfig struct {
	Enabled    bool   `yaml:"enabled" json:"enabled"`
	Listen     string `yaml:"listen" json:"listen"`
	DistDir    string `yaml:"dist_dir" json:"dist_dir"`
	Username   string `yaml:"username" json:"username"`
	Password   string `yaml:"password" json:"-"`
	AuthSecret string `yaml:"auth_secret" json:"-"`
}

// Default returns a sensible baseline configuration.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Name:   "GoLiteSpeed",
			Listen: []string{":8080"},
			Protocols: ProtocolsConfig{
				HTTP1: true,
				HTTP2: true,
			},
		},
		PHP: PHPConfig{
			Enabled:        true,
			Handler:        "lsapi",
			DefaultVersion: "8.3",
			TimeoutSeconds: 30,
			PoolSize:       32,
			Versions: map[string]PHPVersion{
				"8.2": {Socket: "/run/lsphp/lsphp8.2.sock"},
				"8.3": {Socket: "/run/lsphp/lsphp8.3.sock"},
				"8.4": {Socket: "/run/lsphp/lsphp8.4.sock"},
			},
		},
		Cache: CacheConfig{
			Enabled:       true,
			Storage:       "memory",
			MaxSize:       "256MB",
			TTLSeconds:    60,
			BypassCookies: []string{"wordpress_logged_in_", "woocommerce_cart_hash", "PHPSESSID"},
		},
		Compression: CompressionConfig{
			Gzip: true,
		},
		Logging: LoggingConfig{
			Level: "info",
		},
		Admin: AdminConfig{
			Enabled:  true,
			Listen:   ":7080",
			DistDir:  "admin/dashboard/dist",
			Username: "admin",
			Password: "changeme",
		},
	}
}

// Load reads and validates a YAML configuration file.
func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %q: %w", path, err)
	}
	return cfg, nil
}

// Validate ensures required configuration fields are valid.
func (c *Config) Validate() error {
	if len(c.Server.Listen) == 0 {
		return fmt.Errorf("server.listen must not be empty")
	}
	if c.Server.TLS.Enabled && !c.Server.TLS.AutoSSL.Enabled && (c.Server.TLS.CertFile == "" || c.Server.TLS.KeyFile == "") {
		return fmt.Errorf("server.tls.cert_file and key_file are required when tls is enabled without autossl")
	}
	if c.PHP.TimeoutSeconds <= 0 {
		c.PHP.TimeoutSeconds = 30
	}
	if c.PHP.PoolSize <= 0 {
		c.PHP.PoolSize = 32
	}
	return nil
}
