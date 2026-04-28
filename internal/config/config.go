package config

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
)

type Config struct {
	Server      ServerConfig      `json:"server"`
	API         APIConfig         `json:"api"`
	Telegram    TelegramConfig    `json:"telegram"`
	Rotation    RotationConfig    `json:"rotation"`
	HealthCheck HealthCheckConfig `json:"health_check"`
	Geodata     GeodataConfig     `json:"geodata"`
	Users       []User            `json:"users"`
	Runtime     RuntimeConfig     `json:"runtime"`
}

type ServerConfig struct {
	Domain            string         `json:"domain"`
	ListenHost        string         `json:"listen_host"`
	ListenPort        int            `json:"listen_port"`
	InboundTag        string         `json:"inbound_tag"`
	APIListenHost     string         `json:"api_listen_host"`
	APIListenPort     int            `json:"api_listen_port"`
	Reality           RealityConfig  `json:"reality"`
	ClientFingerprint string         `json:"client_fingerprint"`
	ClientSpiderX     string         `json:"client_spider_x"`
	Sniffing          SniffingConfig `json:"sniffing"`
	SmartRouting      SmartRouting   `json:"smart_routing"`
	LogLevel          string         `json:"log_level"`
}

type RealityConfig struct {
	ServerNames []string `json:"server_names"`
	Dest        string   `json:"dest"`
	PrivateKey  string   `json:"private_key"`
	ShortIDs    []string `json:"short_ids"`
	Show        bool     `json:"show"`
}

type SniffingConfig struct {
	Enabled      bool     `json:"enabled"`
	DestOverride []string `json:"dest_override"`
}

type SmartRouting struct {
	Enabled              bool     `json:"enabled"`
	AllowDomains         []string `json:"allow_domains"`
	BlockDomainSuffixes  []string `json:"block_domain_suffixes"`
	BlockRussianGeoIP    bool     `json:"block_russian_geoip"`
	UseGeositeRUCategory bool     `json:"use_geosite_ru_category"`
}

type APIConfig struct {
	ListenAddress   string `json:"listen_address"`
	AuthToken       string `json:"auth_token"`
	ReadTimeoutSec  int    `json:"read_timeout_sec"`
	WriteTimeoutSec int    `json:"write_timeout_sec"`
	IdleTimeoutSec  int    `json:"idle_timeout_sec"`
	ShutdownSec     int    `json:"shutdown_sec"`
}

type TelegramConfig struct {
	BotToken        string   `json:"bot_token"`
	ChatID          string   `json:"chat_id"`
	AdminChatIDs    []string `json:"admin_chat_ids"`
	Enabled         bool     `json:"enabled"`
	PollIntervalSec int      `json:"poll_interval_sec"`
}

type RotationConfig struct {
	Enabled      bool   `json:"enabled"`
	At           string `json:"at"`
	Strategy     string `json:"strategy"`
	NotifyOnBoot bool   `json:"notify_on_boot"`
}

type HealthCheckConfig struct {
	Enabled          bool   `json:"enabled"`
	IntervalMinutes  int    `json:"interval_minutes"`
	TimeoutSec       int    `json:"timeout_sec"`
	ProbeURL         string `json:"probe_url"`
	RestartOnFailure bool   `json:"restart_on_failure"`
}

type GeodataConfig struct {
	Enabled     bool   `json:"enabled"`
	AssetDir    string `json:"asset_dir"`
	UpdateHours int    `json:"update_hours"`
	GeoIPURL    string `json:"geoip_url"`
	GeositeURL  string `json:"geosite_url"`
}

type RuntimeConfig struct {
	XrayConfigPath string `json:"xray_config_path"`
}

type User struct {
	Email          string `json:"email"`
	UUID           string `json:"uuid"`
	Flow           string `json:"flow"`
	TelegramChatID string `json:"telegram_chat_id"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode config file: %w", err)
	}

	if err := cfg.SetDefaults(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (c *Config) SetDefaults() error {
	if c.Server.ListenHost == "" {
		c.Server.ListenHost = "0.0.0.0"
	}
	if c.Server.ListenPort == 0 {
		c.Server.ListenPort = 443
	}
	if c.Server.InboundTag == "" {
		c.Server.InboundTag = "vless-reality"
	}
	if c.Server.APIListenHost == "" {
		c.Server.APIListenHost = "127.0.0.1"
	}
	if c.Server.APIListenPort == 0 {
		c.Server.APIListenPort = 10085
	}
	if c.Server.ClientFingerprint == "" {
		c.Server.ClientFingerprint = "chrome"
	}
	if c.Server.LogLevel == "" {
		c.Server.LogLevel = "warning"
	}
	if !c.Server.Sniffing.Enabled {
		c.Server.Sniffing.Enabled = true
	}
	if len(c.Server.Sniffing.DestOverride) == 0 {
		c.Server.Sniffing.DestOverride = []string{"http", "tls", "quic"}
	}
	if !c.Server.SmartRouting.Enabled {
		c.Server.SmartRouting.Enabled = true
	}
	if len(c.Server.SmartRouting.AllowDomains) == 0 {
		c.Server.SmartRouting.AllowDomains = []string{
			"domain:google.com",
			"domain:gstatic.com",
			"domain:googlevideo.com",
			"domain:youtube.com",
			"domain:youtu.be",
			"domain:ytimg.com",
			"domain:discord.com",
			"domain:discord.gg",
			"domain:discord.media",
			"domain:discordapp.com",
			"domain:discordapp.net",
		}
	}
	if len(c.Server.SmartRouting.BlockDomainSuffixes) == 0 {
		c.Server.SmartRouting.BlockDomainSuffixes = []string{
			"regexp:\\.ru$",
			"regexp:\\.su$",
			"regexp:\\.xn--p1ai$",
			"domain:gosuslugi.ru",
			"domain:yandex.ru",
			"domain:vk.com",
			"domain:mail.ru",
			"domain:ok.ru",
			"domain:dzen.ru",
			"domain:rambler.ru",
		}
	}
	if !c.Server.SmartRouting.BlockRussianGeoIP {
		c.Server.SmartRouting.BlockRussianGeoIP = true
	}
	if !c.Server.SmartRouting.UseGeositeRUCategory {
		c.Server.SmartRouting.UseGeositeRUCategory = true
	}
	if c.API.ListenAddress == "" {
		c.API.ListenAddress = ":8080"
	}
	if c.API.ReadTimeoutSec == 0 {
		c.API.ReadTimeoutSec = 10
	}
	if c.API.WriteTimeoutSec == 0 {
		c.API.WriteTimeoutSec = 15
	}
	if c.API.IdleTimeoutSec == 0 {
		c.API.IdleTimeoutSec = 60
	}
	if c.API.ShutdownSec == 0 {
		c.API.ShutdownSec = 10
	}
	if c.Rotation.At == "" {
		c.Rotation.At = "03:00"
	}
	if c.Rotation.Strategy == "" {
		c.Rotation.Strategy = "short_id"
	}
	if !c.HealthCheck.Enabled {
		c.HealthCheck.Enabled = true
	}
	if c.HealthCheck.IntervalMinutes == 0 {
		c.HealthCheck.IntervalMinutes = 60
	}
	if c.HealthCheck.TimeoutSec == 0 {
		c.HealthCheck.TimeoutSec = 15
	}
	if c.HealthCheck.ProbeURL == "" {
		c.HealthCheck.ProbeURL = "https://www.google.com/generate_204"
	}
	if !c.HealthCheck.RestartOnFailure {
		c.HealthCheck.RestartOnFailure = true
	}
	if !c.Geodata.Enabled {
		c.Geodata.Enabled = true
	}
	if c.Geodata.AssetDir == "" {
		c.Geodata.AssetDir = "xray-assets"
	}
	if c.Geodata.UpdateHours == 0 {
		c.Geodata.UpdateHours = 24
	}
	if c.Geodata.GeoIPURL == "" {
		c.Geodata.GeoIPURL = "https://github.com/XTLS/Xray-core/releases/latest/download/geoip.dat"
	}
	if c.Geodata.GeositeURL == "" {
		c.Geodata.GeositeURL = "https://github.com/XTLS/Xray-core/releases/latest/download/geosite.dat"
	}
	if c.Runtime.XrayConfigPath == "" {
		c.Runtime.XrayConfigPath = "xray.generated.json"
	}
	if c.Telegram.PollIntervalSec == 0 {
		c.Telegram.PollIntervalSec = 3
	}
	if len(c.Telegram.AdminChatIDs) == 0 && c.Telegram.ChatID != "" {
		c.Telegram.AdminChatIDs = []string{c.Telegram.ChatID}
	}
	if c.Server.Reality.PrivateKey == "" {
		privateKey, _, err := GenerateRealityKeyPair()
		if err != nil {
			return fmt.Errorf("generate initial reality private key: %w", err)
		}
		c.Server.Reality.PrivateKey = privateKey
	}
	if len(c.Server.Reality.ShortIDs) == 0 {
		shortID, err := GenerateShortID()
		if err != nil {
			return fmt.Errorf("generate initial short id: %w", err)
		}
		c.Server.Reality.ShortIDs = []string{shortID}
	}
	for i := range c.Users {
		if c.Users[i].Flow == "" {
			c.Users[i].Flow = "xtls-rprx-vision"
		}
		if c.Users[i].UUID == "" {
			c.Users[i].UUID = uuid.NewString()
		}
	}
	return nil
}

func (c *Config) Validate() error {
	if c.Server.Domain == "" {
		return fmt.Errorf("server.domain is required")
	}
	if c.Server.Reality.Dest == "" {
		return fmt.Errorf("server.reality.dest is required")
	}
	if len(c.Server.Reality.ServerNames) == 0 {
		return fmt.Errorf("server.reality.server_names must contain at least one item")
	}
	if c.API.AuthToken == "" {
		return fmt.Errorf("api.auth_token is required")
	}
	if c.Telegram.Enabled && len(c.Telegram.AdminChatIDs) == 0 && c.Telegram.ChatID == "" {
		return fmt.Errorf("telegram.admin_chat_ids or telegram.chat_id is required when telegram is enabled")
	}
	if c.HealthCheck.IntervalMinutes <= 0 {
		return fmt.Errorf("health_check.interval_minutes must be > 0")
	}
	if c.HealthCheck.TimeoutSec <= 0 {
		return fmt.Errorf("health_check.timeout_sec must be > 0")
	}
	if c.Geodata.UpdateHours <= 0 {
		return fmt.Errorf("geodata.update_hours must be > 0")
	}
	switch c.Rotation.Strategy {
	case "short_id", "private_key":
	default:
		return fmt.Errorf("rotation.strategy must be short_id or private_key")
	}
	if _, err := time.Parse("15:04", c.Rotation.At); err != nil {
		return fmt.Errorf("rotation.at must use HH:MM format: %w", err)
	}
	seen := make(map[string]struct{}, len(c.Users))
	for _, user := range c.Users {
		if user.Email == "" {
			return fmt.Errorf("user.email is required")
		}
		if _, ok := seen[user.Email]; ok {
			return fmt.Errorf("duplicate user email: %s", user.Email)
		}
		seen[user.Email] = struct{}{}
		if _, err := uuid.Parse(user.UUID); err != nil {
			return fmt.Errorf("invalid uuid for %s: %w", user.Email, err)
		}
	}
	return nil
}

func (c Config) Clone() Config {
	data, _ := json.Marshal(c)
	var clone Config
	_ = json.Unmarshal(data, &clone)
	return clone
}

func (a APIConfig) ShutdownTimeout() time.Duration {
	return time.Duration(a.ShutdownSec) * time.Second
}

func GenerateRealityKeyPair() (privateKey string, publicKey string, err error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(key.Bytes()), base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

func PublicKeyFromPrivateKey(privateKey string) (string, error) {
	rawKey, err := base64.RawURLEncoding.DecodeString(privateKey)
	if err != nil {
		return "", fmt.Errorf("decode private key: %w", err)
	}
	key, err := ecdh.X25519().NewPrivateKey(rawKey)
	if err != nil {
		return "", fmt.Errorf("parse private key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

func GenerateShortID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", buf[:]), nil
}
