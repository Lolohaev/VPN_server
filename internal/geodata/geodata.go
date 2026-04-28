package geodata

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type Config struct {
	Enabled     bool
	AssetDir    string
	UpdateHours int
	GeoIPURL    string
	GeositeURL  string
}

type Manager struct {
	cfg        Config
	httpClient *http.Client
}

func New(cfg Config) *Manager {
	return &Manager{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 2 * time.Minute,
		},
	}
}

func (m *Manager) UpdateInterval() time.Duration {
	return time.Duration(m.cfg.UpdateHours) * time.Hour
}

func (m *Manager) Ensure(ctx context.Context) (bool, error) {
	if !m.cfg.Enabled {
		return false, nil
	}
	if err := os.MkdirAll(m.cfg.AssetDir, 0o755); err != nil {
		return false, fmt.Errorf("create asset dir: %w", err)
	}
	if err := os.Setenv("xray.location.asset", m.cfg.AssetDir); err != nil {
		return false, fmt.Errorf("set xray.location.asset: %w", err)
	}

	updatedGeoIP, err := m.ensureFile(ctx, "geoip.dat", m.cfg.GeoIPURL)
	if err != nil {
		return false, err
	}
	updatedGeosite, err := m.ensureFile(ctx, "geosite.dat", m.cfg.GeositeURL)
	if err != nil {
		return false, err
	}
	return updatedGeoIP || updatedGeosite, nil
}

func (m *Manager) ensureFile(ctx context.Context, name string, url string) (bool, error) {
	path := filepath.Join(m.cfg.AssetDir, name)
	info, err := os.Stat(path)
	if err == nil && info.Size() > 0 && time.Since(info.ModTime()) < m.UpdateInterval() {
		return false, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("stat %s: %w", name, err)
	}
	if url == "" {
		return false, fmt.Errorf("%s url is empty", name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("create %s request: %w", name, err)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return false, fmt.Errorf("download %s returned %s", name, resp.Status)
	}

	tmpFile, err := os.CreateTemp(m.cfg.AssetDir, name+".tmp-*")
	if err != nil {
		return false, fmt.Errorf("create temp %s: %w", name, err)
	}
	tmpName := tmpFile.Name()
	defer os.Remove(tmpName)

	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		_ = tmpFile.Close()
		return false, fmt.Errorf("write temp %s: %w", name, err)
	}
	if err := tmpFile.Close(); err != nil {
		return false, fmt.Errorf("close temp %s: %w", name, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, fmt.Errorf("replace %s: %w", name, err)
	}
	return true, nil
}
