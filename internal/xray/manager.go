package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	stdhttp "net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"VPN_server/internal/config"

	"github.com/xtls/xray-core/app/proxyman/command"
	statscmd "github.com/xtls/xray-core/app/stats/command"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	xserial "github.com/xtls/xray-core/common/serial"
	core "github.com/xtls/xray-core/core"
	_ "github.com/xtls/xray-core/main/json"
	"github.com/xtls/xray-core/proxy/vless"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const historyLimit = 24

type Manager struct {
	mu            sync.RWMutex
	cfg           config.Config
	configPath    string
	instance      *core.Instance
	apiConn       *grpc.ClientConn
	handlerClient command.HandlerServiceClient
	statsClient   statscmd.StatsServiceClient
	statsHistory  map[string][]int64
	lastTotals    map[string]int64
}

type RotationResult struct {
	Strategy   string `json:"strategy"`
	ShortID    string `json:"short_id,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	ServerName string `json:"server_name,omitempty"`
}

type UserShare struct {
	Email string `json:"email"`
	Link  string `json:"link"`
}

type UserStats struct {
	Email       string `json:"email"`
	Uplink      int64  `json:"uplink"`
	Downlink    int64  `json:"downlink"`
	Total       int64  `json:"total"`
	Online      bool   `json:"online"`
	SampleDelta int64  `json:"sample_delta"`
}

type StatsSnapshot struct {
	CollectedAt  time.Time   `json:"collected_at"`
	Users        []UserStats `json:"users"`
	TotalTraffic int64       `json:"total_traffic"`
	OnlineUsers  []string    `json:"online_users"`
	Graph        string      `json:"graph"`
}

func NewManager(configPath string, cfg config.Config) *Manager {
	return &Manager{
		cfg:          cfg,
		configPath:   configPath,
		statsHistory: make(map[string][]int64),
		lastTotals:   make(map[string]int64),
	}
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startLocked(ctx, m.cfg)
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopLocked()
}

func (m *Manager) Restart(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.restartLocked(ctx, m.cfg)
}

func (m *Manager) Snapshot() config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Clone()
}

func (m *Manager) ListUsers() []config.User {
	m.mu.RLock()
	defer m.mu.RUnlock()
	users := make([]config.User, len(m.cfg.Users))
	copy(users, m.cfg.Users)
	return users
}

func (m *Manager) AddUser(ctx context.Context, user config.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, existing := range m.cfg.Users {
		if existing.Email == user.Email {
			return fmt.Errorf("user %s already exists", user.Email)
		}
	}

	if user.Flow == "" {
		user.Flow = "xtls-rprx-vision"
	}
	if user.UUID == "" {
		return fmt.Errorf("user uuid is required")
	}

	if err := m.addUserRuntime(ctx, user); err != nil {
		return err
	}
	m.cfg.Users = append(m.cfg.Users, user)
	return m.persistLocked()
}

func (m *Manager) DeleteUser(ctx context.Context, email string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	index := slices.IndexFunc(m.cfg.Users, func(user config.User) bool {
		return user.Email == email
	})
	if index == -1 {
		return fmt.Errorf("user %s not found", email)
	}

	if err := m.removeUserRuntime(ctx, email); err != nil {
		return err
	}

	m.cfg.Users = append(m.cfg.Users[:index], m.cfg.Users[index+1:]...)
	delete(m.statsHistory, email)
	delete(m.lastTotals, email)
	return m.persistLocked()
}

func (m *Manager) Rotate(ctx context.Context) (*RotationResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rotateLocked(ctx)
}

func (m *Manager) RotateShortID(ctx context.Context) (*RotationResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	shortID, err := config.GenerateShortID()
	if err != nil {
		return nil, fmt.Errorf("generate short id: %w", err)
	}
	m.cfg.Server.Reality.ShortIDs = []string{shortID}

	if err := m.restartLocked(ctx, m.cfg); err != nil {
		return nil, err
	}
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	publicKey, err := config.PublicKeyFromPrivateKey(m.cfg.Server.Reality.PrivateKey)
	if err != nil {
		return nil, err
	}

	return &RotationResult{
		Strategy:   "short_id",
		ShortID:    shortID,
		PublicKey:  publicKey,
		ServerName: m.currentServerNameLocked(),
	}, nil
}

func (m *Manager) UpdateServerName(ctx context.Context, serverName string) (*RotationResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return nil, fmt.Errorf("server name must not be empty")
	}
	m.cfg.Server.Reality.ServerNames = []string{serverName}

	if err := m.restartLocked(ctx, m.cfg); err != nil {
		return nil, err
	}
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	publicKey, err := config.PublicKeyFromPrivateKey(m.cfg.Server.Reality.PrivateKey)
	if err != nil {
		return nil, err
	}

	return &RotationResult{
		Strategy:   "server_name",
		ShortID:    m.currentShortIDLocked(),
		PublicKey:  publicKey,
		ServerName: serverName,
	}, nil
}

func (m *Manager) ShareLinks() ([]UserShare, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	publicKey, err := config.PublicKeyFromPrivateKey(m.cfg.Server.Reality.PrivateKey)
	if err != nil {
		return nil, err
	}

	shortID := m.currentShortIDLocked()
	serverName := m.currentServerNameLocked()
	spiderX := m.cfg.Server.ClientSpiderX

	items := make([]UserShare, 0, len(m.cfg.Users))
	for _, user := range m.cfg.Users {
		query := []string{
			"encryption=none",
			fmt.Sprintf("flow=%s", user.Flow),
			"security=reality",
			fmt.Sprintf("sni=%s", serverName),
			fmt.Sprintf("fp=%s", m.cfg.Server.ClientFingerprint),
			fmt.Sprintf("pbk=%s", publicKey),
			fmt.Sprintf("sid=%s", shortID),
			"type=tcp",
		}
		if spiderX != "" {
			query = append(query, fmt.Sprintf("spx=%s", spiderX))
		}

		items = append(items, UserShare{
			Email: user.Email,
			Link: fmt.Sprintf(
				"vless://%s@%s:%d?%s#%s",
				user.UUID,
				m.cfg.Server.Domain,
				m.cfg.Server.ListenPort,
				strings.Join(query, "&"),
				user.Email,
			),
		})
	}
	return items, nil
}

func (m *Manager) RenderClientConfigs() ([]string, error) {
	links, err := m.ShareLinks()
	if err != nil {
		return nil, err
	}
	items := make([]string, 0, len(links))
	for _, link := range links {
		items = append(items, link.Link)
	}
	return items, nil
}

func (m *Manager) CollectStats(ctx context.Context) (*StatsSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.statsClient == nil {
		return nil, fmt.Errorf("xray stats client is not ready")
	}

	grpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	onlineResp, err := m.statsClient.GetAllOnlineUsers(grpcCtx, &statscmd.GetAllOnlineUsersRequest{})
	if err != nil {
		return nil, fmt.Errorf("get online users: %w", err)
	}
	onlineSet := make(map[string]struct{}, len(onlineResp.Users))
	for _, user := range onlineResp.Users {
		onlineSet[user] = struct{}{}
	}

	var users []UserStats
	var totalTraffic int64
	for _, user := range m.cfg.Users {
		uplink, err := m.getStatValueLocked(grpcCtx, fmt.Sprintf("user>>>%s>>>traffic>>>uplink", user.Email))
		if err != nil {
			return nil, err
		}
		downlink, err := m.getStatValueLocked(grpcCtx, fmt.Sprintf("user>>>%s>>>traffic>>>downlink", user.Email))
		if err != nil {
			return nil, err
		}

		total := uplink + downlink
		sampleDelta := total - m.lastTotals[user.Email]
		if sampleDelta < 0 {
			sampleDelta = total
		}
		m.lastTotals[user.Email] = total
		m.statsHistory[user.Email] = appendBounded(m.statsHistory[user.Email], sampleDelta, historyLimit)

		_, online := onlineSet[user.Email]
		users = append(users, UserStats{
			Email:       user.Email,
			Uplink:      uplink,
			Downlink:    downlink,
			Total:       total,
			Online:      online,
			SampleDelta: sampleDelta,
		})
		totalTraffic += total
	}

	sort.Slice(users, func(i, j int) bool {
		return users[i].Total > users[j].Total
	})
	graph := formatTrafficGraph(users, m.statsHistory)

	return &StatsSnapshot{
		CollectedAt:  time.Now(),
		Users:        users,
		TotalTraffic: totalTraffic,
		OnlineUsers:  append([]string(nil), onlineResp.Users...),
		Graph:        graph,
	}, nil
}

func (m *Manager) ProbeURL(ctx context.Context, rawURL string) error {
	m.mu.RLock()
	instance := m.instance
	m.mu.RUnlock()

	if instance == nil {
		return fmt.Errorf("xray instance is not running")
	}

	transport := &stdhttp.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network string, address string) (net.Conn, error) {
			dest, err := xnet.ParseDestination(network + ":" + address)
			if err != nil {
				return nil, err
			}
			return core.Dial(ctx, instance, dest)
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        1,
		IdleConnTimeout:     10 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &stdhttp.Client{
		Transport: transport,
	}

	req, err := stdhttp.NewRequestWithContext(ctx, stdhttp.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("create probe request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe url %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))

	if resp.StatusCode >= 500 {
		return fmt.Errorf("probe url %s returned %s", rawURL, resp.Status)
	}
	return nil
}

func (m *Manager) startLocked(ctx context.Context, cfg config.Config) error {
	xrayJSON, err := buildXrayConfig(cfg)
	if err != nil {
		return err
	}
	if err := writeFileAtomically(cfg.Runtime.XrayConfigPath, xrayJSON); err != nil {
		return fmt.Errorf("write generated xray config: %w", err)
	}

	instance, err := core.StartInstance("json", xrayJSON)
	if err != nil {
		return fmt.Errorf("start xray instance: %w", err)
	}

	conn, err := dialXrayAPI(ctx, cfg.Server.APIListenHost, cfg.Server.APIListenPort)
	if err != nil {
		_ = instance.Close()
		return fmt.Errorf("dial xray api: %w", err)
	}

	m.instance = instance
	m.apiConn = conn
	m.handlerClient = command.NewHandlerServiceClient(conn)
	m.statsClient = statscmd.NewStatsServiceClient(conn)
	m.cfg = cfg
	return nil
}

func (m *Manager) restartLocked(ctx context.Context, cfg config.Config) error {
	if err := m.stopLocked(); err != nil {
		return err
	}
	return m.startLocked(ctx, cfg)
}

func (m *Manager) stopLocked() error {
	var errs []error
	if m.apiConn != nil {
		errs = append(errs, m.apiConn.Close())
		m.apiConn = nil
		m.handlerClient = nil
		m.statsClient = nil
	}
	if m.instance != nil {
		errs = append(errs, m.instance.Close())
		m.instance = nil
	}
	return join(errs...)
}

func (m *Manager) addUserRuntime(ctx context.Context, user config.User) error {
	if m.handlerClient == nil {
		return fmt.Errorf("xray api client is not ready")
	}

	grpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, err := m.handlerClient.AlterInbound(grpcCtx, &command.AlterInboundRequest{
		Tag: m.cfg.Server.InboundTag,
		Operation: xserial.ToTypedMessage(&command.AddUserOperation{
			User: &protocol.User{
				Email: user.Email,
				Account: xserial.ToTypedMessage(&vless.Account{
					Id:   user.UUID,
					Flow: user.Flow,
				}),
			},
		}),
	})
	if err != nil {
		return fmt.Errorf("xray add user: %w", err)
	}
	return nil
}

func (m *Manager) removeUserRuntime(ctx context.Context, email string) error {
	if m.handlerClient == nil {
		return fmt.Errorf("xray api client is not ready")
	}

	grpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, err := m.handlerClient.AlterInbound(grpcCtx, &command.AlterInboundRequest{
		Tag: m.cfg.Server.InboundTag,
		Operation: xserial.ToTypedMessage(&command.RemoveUserOperation{
			Email: email,
		}),
	})
	if err != nil {
		return fmt.Errorf("xray remove user: %w", err)
	}
	return nil
}

func (m *Manager) rotateLocked(ctx context.Context) (*RotationResult, error) {
	result := &RotationResult{Strategy: m.cfg.Rotation.Strategy}
	switch m.cfg.Rotation.Strategy {
	case "short_id":
		shortID, err := config.GenerateShortID()
		if err != nil {
			return nil, fmt.Errorf("generate short id: %w", err)
		}
		m.cfg.Server.Reality.ShortIDs = []string{shortID}
		result.ShortID = shortID
	case "private_key":
		privateKey, publicKey, err := config.GenerateRealityKeyPair()
		if err != nil {
			return nil, fmt.Errorf("generate reality keypair: %w", err)
		}
		m.cfg.Server.Reality.PrivateKey = privateKey
		result.PublicKey = publicKey
	default:
		return nil, fmt.Errorf("unsupported rotation strategy: %s", m.cfg.Rotation.Strategy)
	}

	if err := m.restartLocked(ctx, m.cfg); err != nil {
		return nil, err
	}
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	if result.PublicKey == "" {
		publicKey, err := config.PublicKeyFromPrivateKey(m.cfg.Server.Reality.PrivateKey)
		if err != nil {
			return nil, err
		}
		result.PublicKey = publicKey
	}
	result.ServerName = m.currentServerNameLocked()
	if result.ShortID == "" {
		result.ShortID = m.currentShortIDLocked()
	}

	return result, nil
}

func (m *Manager) getStatValueLocked(ctx context.Context, name string) (int64, error) {
	resp, err := m.statsClient.GetStats(ctx, &statscmd.GetStatsRequest{Name: name})
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return 0, nil
		}
		return 0, fmt.Errorf("get stat %s: %w", name, err)
	}
	if resp.Stat == nil {
		return 0, nil
	}
	return resp.Stat.Value, nil
}

func (m *Manager) persistLocked() error {
	cfgBytes, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal app config: %w", err)
	}
	if err := writeFileAtomically(m.configPath, cfgBytes); err != nil {
		return fmt.Errorf("persist app config: %w", err)
	}
	return nil
}

func (m *Manager) currentServerNameLocked() string {
	if len(m.cfg.Server.Reality.ServerNames) == 0 {
		return ""
	}
	return m.cfg.Server.Reality.ServerNames[0]
}

func (m *Manager) currentShortIDLocked() string {
	if len(m.cfg.Server.Reality.ShortIDs) == 0 {
		return ""
	}
	return m.cfg.Server.Reality.ShortIDs[0]
}

func dialXrayAPI(ctx context.Context, host string, port int) (*grpc.ClientConn, error) {
	address := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return grpc.DialContext(
		dialCtx,
		address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithBlock(),
	)
}

func buildXrayConfig(cfg config.Config) ([]byte, error) {
	clients := make([]map[string]any, 0, len(cfg.Users))
	for _, user := range cfg.Users {
		clients = append(clients, map[string]any{
			"id":    user.UUID,
			"email": user.Email,
			"flow":  user.Flow,
		})
	}

	rules := []map[string]any{
		{
			"type":        "field",
			"inboundTag":  []string{"api-inbound"},
			"outboundTag": "api",
		},
	}

	if cfg.Server.SmartRouting.Enabled {
		if len(cfg.Server.SmartRouting.AllowDomains) > 0 {
			rules = append(rules, map[string]any{
				"type":        "field",
				"domain":      cfg.Server.SmartRouting.AllowDomains,
				"outboundTag": "direct",
			})
		}

		blockDomains := make([]string, 0, len(cfg.Server.SmartRouting.BlockDomainSuffixes)+1)
		blockDomains = append(blockDomains, cfg.Server.SmartRouting.BlockDomainSuffixes...)
		if cfg.Server.SmartRouting.UseGeositeRUCategory {
			blockDomains = append(blockDomains, "geosite:category-ru")
		}
		if len(blockDomains) > 0 {
			rules = append(rules, map[string]any{
				"type":        "field",
				"domain":      blockDomains,
				"outboundTag": "blocked",
			})
		}

		if cfg.Server.SmartRouting.BlockRussianGeoIP {
			rules = append(rules, map[string]any{
				"type":        "field",
				"ip":          []string{"geoip:ru"},
				"outboundTag": "blocked",
			})
		}
	}

	xrayConfig := map[string]any{
		"log": map[string]any{
			"loglevel": cfg.Server.LogLevel,
		},
		"api": map[string]any{
			"tag":      "api",
			"services": []string{"HandlerService", "StatsService"},
		},
		"policy": map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"statsUserUplink":   true,
					"statsUserDownlink": true,
					"statsUserOnline":   true,
				},
			},
			"system": map[string]any{
				"statsInboundUplink":   true,
				"statsInboundDownlink": true,
			},
		},
		"inbounds": []map[string]any{
			{
				"tag":      cfg.Server.InboundTag,
				"listen":   cfg.Server.ListenHost,
				"port":     cfg.Server.ListenPort,
				"protocol": "vless",
				"settings": map[string]any{
					"clients":    clients,
					"decryption": "none",
				},
				"sniffing": map[string]any{
					"enabled":      cfg.Server.Sniffing.Enabled,
					"destOverride": cfg.Server.Sniffing.DestOverride,
				},
				"streamSettings": map[string]any{
					"network":  "tcp",
					"security": "reality",
					"realitySettings": map[string]any{
						"show":        cfg.Server.Reality.Show,
						"dest":        cfg.Server.Reality.Dest,
						"serverNames": cfg.Server.Reality.ServerNames,
						"privateKey":  cfg.Server.Reality.PrivateKey,
						"shortIds":    cfg.Server.Reality.ShortIDs,
					},
				},
			},
			{
				"tag":      "api-inbound",
				"listen":   cfg.Server.APIListenHost,
				"port":     cfg.Server.APIListenPort,
				"protocol": "dokodemo-door",
				"settings": map[string]any{
					"address": "127.0.0.1",
				},
			},
		},
		"outbounds": []map[string]any{
			{
				"tag":      "direct",
				"protocol": "freedom",
			},
			{
				"tag":      "blocked",
				"protocol": "blackhole",
			},
		},
		"routing": map[string]any{
			"domainStrategy": "IPIfNonMatch",
			"rules":          rules,
		},
	}

	data, err := json.MarshalIndent(xrayConfig, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal xray config: %w", err)
	}
	return data, nil
}

func writeFileAtomically(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	tmpFile, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	defer os.Remove(tmpName)

	if _, err := bytes.NewReader(data).WriteTo(tmpFile); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func appendBounded(items []int64, value int64, limit int) []int64 {
	items = append(items, value)
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	return items
}

func formatTrafficGraph(users []UserStats, history map[string][]int64) string {
	if len(users) == 0 {
		return "No users"
	}
	var lines []string
	for _, user := range users {
		lines = append(lines, fmt.Sprintf(
			"%s %s %s",
			padRight(user.Email, 12),
			spark(history[user.Email]),
			humanBytes(user.Total),
		))
	}
	return strings.Join(lines, "\n")
}

func spark(values []int64) string {
	if len(values) == 0 {
		return "........"
	}
	const blocks = "▁▂▃▄▅▆▇█"
	var max int64
	for _, value := range values {
		if value > max {
			max = value
		}
	}
	if max == 0 {
		return strings.Repeat("▁", len(values))
	}
	var b strings.Builder
	for _, value := range values {
		index := int((value * int64(len(blocks)-1)) / max)
		b.WriteByte(blocks[index])
	}
	return b.String()
}

func humanBytes(value int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	size := float64(value)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f%s", size, units[unit])
}

func padRight(value string, width int) string {
	if len(value) >= width {
		return value
	}
	return value + strings.Repeat(" ", width-len(value))
}

func join(errs ...error) error {
	var filtered []error
	for _, err := range errs {
		if err != nil {
			filtered = append(filtered, err)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return fmt.Errorf("%v", filtered)
}
