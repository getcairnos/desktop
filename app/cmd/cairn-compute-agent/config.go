package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"cairnhelper/internal/computecore"
)

// AgentConfig is persisted at /etc/cairn-compute-agent/config.json (root) or
// ~/.config/cairn-compute-agent/config.json (non-root) with strict 0600 permissions.
type AgentConfig struct {
	NodeID               string                              `json:"node_id"`
	NodeName             string                              `json:"node_name"`
	RouterURL            string                              `json:"router_url"`
	HostToken            string                              `json:"host_token"`
	GatewayToken         string                              `json:"gateway_token"`
	BindIP               string                              `json:"bind_ip,omitempty"`
	GatewayPort          int                                 `json:"gateway_port"`
	ShareScope           string                              `json:"share_scope"`
	PreferredEngine      string                              `json:"preferred_engine,omitempty"`
	DisableGateway       bool                                `json:"disable_gateway,omitempty"`
	HeartbeatIntervalSec int                                 `json:"heartbeat_interval_sec,omitempty"`
	OllamaBaseURL        string                              `json:"ollama_base_url,omitempty"`
	LMStudioBaseURL      string                              `json:"lm_studio_base_url,omitempty"`
	CustomEndpoints      []computecore.CustomLocalAIEndpoint `json:"custom_endpoints,omitempty"`
	MultiIPBinds         []computecore.MultiIPBindRule       `json:"multi_ip_binds,omitempty"`
	QueueWaitTimeoutSec  int                                 `json:"queue_wait_timeout_sec,omitempty"`
	WarmupQuota          computecore.WarmupQuotaConfig       `json:"warmup_quota,omitempty"`
	CLIAutoUpdate        computecore.CLIAutoUpdateConfig     `json:"cli_auto_update,omitempty"`
}

const (
	systemConfigPath = "/etc/cairn-compute-agent/config.json"
)

func defaultConfigPath() string {
	if runtime.GOOS != "windows" {
		if os.Geteuid() == 0 {
			return systemConfigPath
		}
		if _, err := os.Stat(systemConfigPath); err == nil {
			if f, oErr := os.OpenFile(systemConfigPath, os.O_RDONLY, 0); oErr == nil {
				_ = f.Close()
				return systemConfigPath
			}
		}
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "cairn-compute-agent", "config.json")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".config", "cairn-compute-agent", "config.json")
	}
	return "cairn-compute-agent.json"
}

func resolveConfigPath(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	return defaultConfigPath()
}

func generateNodeID(prefix string) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "-node"
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(b[:]))
}

func defaultNodeName() string {
	if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
		return strings.TrimSpace(hn)
	}
	return "linux-compute-node"
}

func loadConfig(path string) (AgentConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AgentConfig{}, err
	}
	var cfg AgentConfig
	if err := json.Unmarshal(computecore.StripUTF8BOM(data), &cfg); err != nil {
		return AgentConfig{}, fmt.Errorf("解析配置文件失败 (%s): %w", path, err)
	}
	if cfg.GatewayPort <= 0 || cfg.GatewayPort > 65535 {
		cfg.GatewayPort = computecore.DefaultHeadlessGatewayPort
	}
	if cfg.HeartbeatIntervalSec <= 0 {
		cfg.HeartbeatIntervalSec = 20
	}
	cfg.ShareScope = computecore.NormalizeComputeShareScope(cfg.ShareScope, true)
	cfg.PreferredEngine = computecore.NormalizePreferredComputeEngine(cfg.PreferredEngine)
	cfg.WarmupQuota = computecore.NormalizeWarmupQuotaConfig(cfg.WarmupQuota)
	cfg.CLIAutoUpdate = computecore.NormalizeCLIAutoUpdateConfig(cfg.CLIAutoUpdate)
	if strings.TrimSpace(cfg.NodeID) == "" {
		cfg.NodeID = generateNodeID(runtime.GOOS)
	}
	if strings.TrimSpace(cfg.NodeName) == "" {
		cfg.NodeName = defaultNodeName()
	}
	if strings.TrimSpace(cfg.RouterURL) == "" {
		return AgentConfig{}, errors.New("配置缺少 router_url，请重新执行 init")
	}
	if strings.TrimSpace(cfg.HostToken) == "" {
		return AgentConfig{}, errors.New("配置缺少 host_token，请重新执行 init")
	}
	return cfg, nil
}

func saveConfig(path string, cfg AgentConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return computecore.WriteFileAtomic0600(path, b)
}
