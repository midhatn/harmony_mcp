package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/midhatn/harmony_mcp/internal/config"
)

type externalMCPConfigFile struct {
	MCPServers map[string]externalMCPServerEntry `json:"mcpServers"`
}

type externalMCPServerEntry struct {
	Command     string               `json:"command"`
	Args        []string             `json:"args,omitempty"`
	Env         map[string]string    `json:"env,omitempty"`
	Cwd         string               `json:"cwd,omitempty"`
	Description string               `json:"description,omitempty"`
	LazyStart   *bool                `json:"lazy_start,omitempty"`
	TimeoutSec  int                  `json:"timeout_sec,omitempty"`
	ToolFilter  config.HubToolFilter `json:"tool_filter,omitempty"`
}

// LoadMCPServersJSON parses a standard Claude Desktop / Cursor / Gemini CLI mcpServers JSON file.
func LoadMCPServersJSON(path string) (map[string]config.HubServerConfig, error) {
	expanded := os.ExpandEnv(strings.TrimSpace(path))
	data, err := os.ReadFile(expanded)
	if err != nil {
		return nil, fmt.Errorf("read hub config %q: %w", expanded, err)
	}
	var doc externalMCPConfigFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse hub config %q: %w", expanded, err)
	}
	out := make(map[string]config.HubServerConfig, len(doc.MCPServers))
	for name, entry := range doc.MCPServers {
		cleanName := strings.TrimSpace(name)
		if cleanName == "" || strings.TrimSpace(entry.Command) == "" {
			continue
		}
		out[cleanName] = config.HubServerConfig{
			Transport:   "stdio",
			Command:     entry.Command,
			Args:        entry.Args,
			Env:         entry.Env,
			Cwd:         entry.Cwd,
			Description: entry.Description,
			LazyStart:   entry.LazyStart,
			TimeoutSec:  entry.TimeoutSec,
			ToolFilter:  entry.ToolFilter,
		}
	}
	return out, nil
}

// MergeConfigFiles loads all JSON files listed in cfg.ConfigFiles and extraFiles into cfg.Servers.
// Explicit entries in cfg.Servers take precedence over imported files.
func MergeConfigFiles(cfg config.HubConfig, extraFiles []string) (config.HubConfig, error) {
	if cfg.Servers == nil {
		cfg.Servers = map[string]config.HubServerConfig{}
	}
	allFiles := append([]string(nil), cfg.ConfigFiles...)
	allFiles = append(allFiles, extraFiles...)
	for _, f := range allFiles {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		loaded, err := LoadMCPServersJSON(f)
		if err != nil {
			return cfg, err
		}
		for name, srv := range loaded {
			if _, exists := cfg.Servers[name]; !exists {
				cfg.Servers[name] = srv
			}
		}
	}
	if cfg.Enabled == nil && len(cfg.Servers) > 0 {
		t := true
		cfg.Enabled = &t
	}
	return cfg, nil
}
