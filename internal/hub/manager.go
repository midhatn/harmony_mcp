package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// ServerStatus summarizes a configured downstream stdio MCP server.
type ServerStatus struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Running     bool   `json:"running"`
	ToolCount   int    `json:"tool_count"`
	Route       string `json:"route"`
	SpawnCount  int    `json:"spawn_count,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

// ToolMatch represents a compact discovered downstream tool returned by hub_search_tools.
type ToolMatch struct {
	Server      string `json:"server"`
	Tool        string `json:"tool"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only"`
	InputSchema any    `json:"input_schema,omitempty"`
}

type managedServer struct {
	name string
	cfg  config.HubServerConfig

	mu          sync.Mutex
	client      *mcp.Client
	session     *mcp.ClientSession
	tools       []*mcp.Tool
	toolMap     map[string]*mcp.Tool
	indexed     bool
	running     bool
	activeCalls int
	lastUsed    time.Time
	spawnCount  int
	lastError   string

	proxyMu         sync.Mutex
	proxyHandler    http.Handler
	proxyCacheStamp string
}

// Options configures the embedded stdio MCP Hub Manager.
type Options struct {
	Config            config.HubConfig
	Policy            *policy.Engine
	Transport         string
	Version           string
	OnActivity        func(toolName, label string)
	IdleCheckInterval time.Duration // optional override for tests (default 30s)
}

// Manager supervises downstream local stdio MCP servers with lazy spawn, idle reaping,
// policy enforcement, audit logging, compact meta-routing, and per-server HTTP proxies.
type Manager struct {
	cfg         config.HubConfig
	pol         *policy.Engine
	transport   string
	version     string
	onActivity  func(toolName, label string)
	idleTimeout time.Duration
	checkEvery  time.Duration
	mu          sync.RWMutex
	servers     map[string]*managedServer
	reapStop    chan struct{}
	reapDone    chan struct{}
	closeOnce   sync.Once
}

// NewManager creates and initializes an embedded stdio MCP Hub manager.
func NewManager(opts Options) *Manager {
	idleSec := opts.Config.IdleShutdownSec
	var idleDur time.Duration
	if idleSec > 0 {
		idleDur = time.Duration(idleSec) * time.Second
	}
	checkEvery := opts.IdleCheckInterval
	if checkEvery <= 0 {
		checkEvery = 30 * time.Second
		if idleDur > 0 && idleDur/2 < checkEvery {
			checkEvery = max(50*time.Millisecond, idleDur/2)
		}
	}
	ver := opts.Version
	if ver == "" {
		ver = "dev"
	}

	m := &Manager{
		cfg:         opts.Config,
		pol:         opts.Policy,
		transport:   opts.Transport,
		version:     ver,
		onActivity:  opts.OnActivity,
		idleTimeout: idleDur,
		checkEvery:  checkEvery,
		servers:     make(map[string]*managedServer, len(opts.Config.Servers)),
		reapStop:    make(chan struct{}),
		reapDone:    make(chan struct{}),
	}

	for name, scfg := range opts.Config.Servers {
		clean := strings.TrimSpace(name)
		if clean == "" || strings.TrimSpace(scfg.Command) == "" {
			continue
		}
		m.servers[clean] = &managedServer{
			name:    clean,
			cfg:     scfg,
			toolMap: make(map[string]*mcp.Tool),
		}
	}

	go m.reapLoop()
	return m
}

// ServerCount returns the number of configured downstream Hub servers.
func (m *Manager) ServerCount() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.servers)
}

// WarmEager starts any Hub servers explicitly configured with lazy_start: false.
func (m *Manager) WarmEager(ctx context.Context) {
	if m == nil {
		return
	}
	if m.pol != nil && m.pol.Paused() {
		return
	}
	m.mu.RLock()
	list := make([]*managedServer, 0, len(m.servers))
	for _, ms := range m.servers {
		if !ms.cfg.Lazy() {
			list = append(list, ms)
		}
	}
	m.mu.RUnlock()
	for _, ms := range list {
		if m.pol != nil && !m.pol.ToolAllowed("hub:"+ms.name, true) {
			continue
		}
		go func(s *managedServer) {
			_, _ = m.ensureConnected(ctx, s)
		}(ms)
	}
}

// Close stops the idle reaper and terminates all running downstream stdio subprocesses.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		close(m.reapStop)
		<-m.reapDone
		m.mu.RLock()
		list := make([]*managedServer, 0, len(m.servers))
		for _, ms := range m.servers {
			list = append(list, ms)
		}
		m.mu.RUnlock()
		for _, ms := range list {
			ms.mu.Lock()
			if ms.session != nil {
				_ = ms.session.Close()
				ms.session = nil
			}
			ms.running = false
			ms.mu.Unlock()
		}
	})
	return nil
}

func (m *Manager) reapLoop() {
	defer close(m.reapDone)
	if m.idleTimeout <= 0 {
		<-m.reapStop
		return
	}
	ticker := time.NewTicker(m.checkEvery)
	defer ticker.Stop()
	for {
		select {
		case <-m.reapStop:
			return
		case now := <-ticker.C:
			m.ReapIdle(now)
		}
	}
}

// ReapIdle closes downstream stdio subprocesses that have been idle longer than idleTimeout.
func (m *Manager) ReapIdle(now time.Time) int {
	if m == nil || m.idleTimeout <= 0 {
		return 0
	}
	m.mu.RLock()
	list := make([]*managedServer, 0, len(m.servers))
	for _, ms := range m.servers {
		list = append(list, ms)
	}
	m.mu.RUnlock()

	reaped := 0
	for _, ms := range list {
		ms.mu.Lock()
		if ms.running && ms.session != nil && ms.activeCalls == 0 && now.Sub(ms.lastUsed) >= m.idleTimeout {
			_ = ms.session.Close()
			ms.session = nil
			ms.running = false
			reaped++
		}
		ms.mu.Unlock()
	}
	return reaped
}

// ListServers returns status summaries for all configured downstream Hub servers without spawning them.
func (m *Manager) ListServers() []ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	names := make([]string, 0, len(m.servers))
	for k := range m.servers {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]ServerStatus, 0, len(names))
	for _, name := range names {
		ms := m.servers[name]
		ms.mu.Lock()
		out = append(out, ServerStatus{
			Name:        ms.name,
			Description: ms.cfg.Description,
			Running:     ms.running,
			ToolCount:   len(ms.tools),
			Route:       "/mcp/s/" + ms.name,
			SpawnCount:  ms.spawnCount,
			LastError:   ms.lastError,
		})
		ms.mu.Unlock()
	}
	m.mu.RUnlock()
	return out
}

func (m *Manager) getServer(name string) (*managedServer, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ms, ok := m.servers[strings.TrimSpace(name)]
	return ms, ok
}

func (m *Manager) ensureConnected(ctx context.Context, ms *managedServer) (*mcp.ClientSession, error) {
	ms.mu.Lock()
	defer ms.mu.Unlock()

	if ms.running && ms.session != nil {
		ms.lastUsed = time.Now()
		return ms.session, nil
	}

	timeout := time.Duration(ms.cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	connCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(ms.cfg.Command, ms.cfg.Args...)
	if ms.cfg.Cwd != "" {
		cmd.Dir = os.ExpandEnv(ms.cfg.Cwd)
	}
	if len(ms.cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range ms.cfg.Env {
			env = append(env, k+"="+os.ExpandEnv(v))
		}
		cmd.Env = env
	}

	client := mcp.NewClient(&mcp.Implementation{
		Name:    "harmony-mcp-hub",
		Version: m.version,
	}, nil)

	session, err := client.Connect(connCtx, &mcp.CommandTransport{
		Command:           cmd,
		TerminateDuration: 3 * time.Second,
	}, nil)
	if err != nil {
		ms.lastError = err.Error()
		return nil, fmt.Errorf("connect hub server %q: %w", ms.name, err)
	}

	listRes, err := session.ListTools(connCtx, nil)
	if err != nil {
		_ = session.Close()
		ms.lastError = err.Error()
		return nil, fmt.Errorf("list tools for hub server %q: %w", ms.name, err)
	}

	filtered := filterTools(listRes.Tools, ms.cfg.ToolFilter)
	tmap := make(map[string]*mcp.Tool, len(filtered))
	for _, t := range filtered {
		tmap[t.Name] = t
	}

	ms.client = client
	ms.session = session
	ms.tools = filtered
	ms.toolMap = tmap
	ms.indexed = true
	ms.running = true
	ms.spawnCount++
	ms.lastError = ""
	ms.lastUsed = time.Now()
	return session, nil
}

// ListServerTools returns filtered tools for a single server, lazily spawning it if not yet indexed.
func (m *Manager) ListServerTools(ctx context.Context, serverName string) ([]*mcp.Tool, error) {
	ms, ok := m.getServer(serverName)
	if !ok {
		return nil, fmt.Errorf("unknown hub server %q", serverName)
	}
	if m.pol != nil {
		if err := m.pol.PreCheckTool("hub:" + ms.name); err != nil {
			return nil, err
		}
	}
	ms.mu.Lock()
	if ms.indexed {
		out := append([]*mcp.Tool(nil), ms.tools...)
		ms.mu.Unlock()
		return out, nil
	}
	ms.mu.Unlock()

	if _, err := m.ensureConnected(ctx, ms); err != nil {
		return nil, err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return append([]*mcp.Tool(nil), ms.tools...), nil
}

// SearchTools searches tools across configured Hub servers (optionally scoped to serverFilter)
// and returns compact matches suitable for mobile LLM tool selection.
func (m *Manager) SearchTools(ctx context.Context, query, serverFilter string, limit int) ([]ToolMatch, error) {
	if m.pol != nil {
		if m.pol.Paused() {
			return nil, policy.ErrPaused
		}
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}

	m.mu.RLock()
	var targets []*managedServer
	for name, ms := range m.servers {
		if serverFilter != "" && !strings.EqualFold(name, strings.TrimSpace(serverFilter)) {
			continue
		}
		targets = append(targets, ms)
	}
	m.mu.RUnlock()

	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })

	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	type scoredMatch struct {
		score int
		match ToolMatch
	}
	var scored []scoredMatch

	for _, ms := range targets {
		toolList, err := m.ListServerTools(ctx, ms.name)
		if err != nil {
			continue
		}
		for _, tl := range toolList {
			readOnly := tl.Annotations != nil && tl.Annotations.ReadOnlyHint
			if m.pol != nil && !m.pol.ToolAllowed("hub:"+ms.name+":"+tl.Name, readOnly) {
				continue
			}
			score := scoreToolMatch(ms.name, tl, terms)
			if len(terms) > 0 && score <= 0 {
				continue
			}
			scored = append(scored, scoredMatch{
				score: score,
				match: ToolMatch{
					Server:      ms.name,
					Tool:        tl.Name,
					Title:       tl.Title,
					Description: truncateDesc(tl.Description, 160),
					ReadOnly:    readOnly,
					InputSchema: tl.InputSchema,
				},
			})
		}
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if scored[i].match.Server != scored[j].match.Server {
			return scored[i].match.Server < scored[j].match.Server
		}
		return scored[i].match.Tool < scored[j].match.Tool
	})

	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]ToolMatch, len(scored))
	for i, s := range scored {
		out[i] = s.match
	}
	return out, nil
}

// CallTool invokes a downstream stdio MCP tool with full policy profile, kill-switch, rate-limit,
// audit.jsonl logging, and activity overlay enforcement.
func (m *Manager) CallTool(ctx context.Context, serverName, toolName string, args map[string]any) (*mcp.CallToolResult, error) {
	start := time.Now()
	serverName = strings.TrimSpace(serverName)
	toolName = strings.TrimSpace(toolName)
	if serverName == "" || toolName == "" {
		return nil, errors.New("server and tool are required")
	}

	ms, ok := m.getServer(serverName)
	if !ok {
		return nil, fmt.Errorf("unknown hub server %q", serverName)
	}

	auditTool := "hub:" + ms.name + ":" + toolName
	clientID := "local-stdio"
	if ti := mcpauth.TokenInfoFromContext(ctx); ti != nil && ti.UserID != "" {
		clientID = ti.UserID
	}
	argsSummary := ""
	if b, err := json.Marshal(args); err == nil {
		argsSummary = string(b)
	}

	// Enforce kill-switch, disabled server/tool rules, and rate limit BEFORE spawning any subprocess.
	if m.pol != nil {
		if err := m.pol.PreCheckTool("hub:"+ms.name, auditTool); err != nil {
			m.recordAudit(clientID, auditTool, argsSummary, start, err)
			return nil, err
		}
		// If tool metadata is already indexed, perform the full policy check before ensureConnected
		// so readonly-disallowed tools never respawn a reaped server.
		ms.mu.Lock()
		indexed := ms.indexed
		cachedTool := ms.toolMap[toolName]
		ms.mu.Unlock()
		if indexed {
			if cachedTool == nil {
				err := fmt.Errorf("tool %q not found or blocked on hub server %q", toolName, ms.name)
				m.recordAudit(clientID, auditTool, argsSummary, start, err)
				return nil, err
			}
			cachedReadOnly := cachedTool.Annotations != nil && cachedTool.Annotations.ReadOnlyHint
			if !m.pol.ToolAllowed(auditTool, cachedReadOnly) {
				err := fmt.Errorf("%w: %s", policy.ErrToolDenied, auditTool)
				m.recordAudit(clientID, auditTool, argsSummary, start, err)
				return nil, err
			}
		}
	}

	// Ensure server is connected & tool metadata is indexed so we know ReadOnlyHint.
	session, err := m.ensureConnected(ctx, ms)
	if err != nil {
		m.recordAudit(clientID, auditTool, argsSummary, start, err)
		return nil, err
	}

	ms.mu.Lock()
	tl, allowed := ms.toolMap[toolName]
	ms.mu.Unlock()
	if !allowed || tl == nil {
		err := fmt.Errorf("tool %q not found or blocked on hub server %q", toolName, ms.name)
		m.recordAudit(clientID, auditTool, argsSummary, start, err)
		return nil, err
	}

	readOnly := tl.Annotations != nil && tl.Annotations.ReadOnlyHint
	if m.pol != nil {
		if err := m.pol.CheckTool(auditTool, readOnly); err != nil {
			m.recordAudit(clientID, auditTool, argsSummary, start, err)
			return nil, err
		}
	}

	if m.onActivity != nil {
		m.onActivity(auditTool, fmt.Sprintf("%s · %s/%s", tools.ClientNameFromContext(ctx), ms.name, toolName))
	}

	timeout := time.Duration(ms.cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if args == nil {
		args = map[string]any{}
	}

	ms.mu.Lock()
	ms.activeCalls++
	ms.lastUsed = time.Now()
	ms.mu.Unlock()
	defer func() {
		ms.mu.Lock()
		ms.activeCalls--
		ms.lastUsed = time.Now()
		ms.mu.Unlock()
	}()

	res, err := session.CallTool(callCtx, &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	// Only tear down the session on genuine transport disconnects (never on JSON-RPC application
	// errors), and only automatically retry read-only tools so non-idempotent mutations are never
	// double-executed.
	if err != nil && callCtx.Err() == nil && isTransportDisconnect(err) {
		ms.mu.Lock()
		if ms.session == session {
			_ = ms.session.Close()
			ms.session = nil
			ms.running = false
		}
		ms.mu.Unlock()

		if readOnly {
			if retrySess, rErr := m.ensureConnected(callCtx, ms); rErr == nil {
				res, err = retrySess.CallTool(callCtx, &mcp.CallToolParams{
					Name:      toolName,
					Arguments: args,
				})
			}
		}
	}

	m.recordAudit(clientID, auditTool, argsSummary, start, err)
	return res, err
}

func isTransportDisconnect(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, os.ErrClosed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "client is closing") ||
		strings.Contains(msg, "connection closed") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "eof")
}

func (m *Manager) recordAudit(clientID, toolName, argsSummary string, start time.Time, err error) {
	if m.pol == nil {
		return
	}
	ev := policy.AuditEvent{
		ClientID:   clientID,
		Transport:  m.transport,
		Tool:       toolName,
		Args:       argsSummary,
		DurationMs: time.Since(start).Milliseconds(),
		OK:         err == nil,
	}
	if err != nil {
		ev.Error = err.Error()
	}
	m.pol.RecordAudit(ev)
}

func filterTools(all []*mcp.Tool, f config.HubToolFilter) []*mcp.Tool {
	mode := strings.ToLower(strings.TrimSpace(f.Mode))
	if mode == "" {
		return append([]*mcp.Tool(nil), all...)
	}
	// Fail CLOSED when allowlist mode is explicitly configured with an empty list.
	if mode == "allow" && len(f.List) == 0 {
		return nil
	}
	if mode == "block" && len(f.List) == 0 {
		return append([]*mcp.Tool(nil), all...)
	}
	set := make(map[string]bool, len(f.List))
	for _, n := range f.List {
		set[strings.ToLower(strings.TrimSpace(n))] = true
	}
	var out []*mcp.Tool
	for _, tl := range all {
		inSet := set[strings.ToLower(tl.Name)]
		if (mode == "allow" && inSet) || (mode == "block" && !inSet) {
			out = append(out, tl)
		}
	}
	return out
}

func scoreToolMatch(serverName string, tl *mcp.Tool, terms []string) int {
	if len(terms) == 0 {
		return 1
	}
	sLow := strings.ToLower(serverName)
	nLow := strings.ToLower(tl.Name)
	dLow := strings.ToLower(tl.Description)
	score := 0
	for _, term := range terms {
		switch {
		case nLow == term:
			score += 100
		case strings.Contains(nLow, term):
			score += 40
		case strings.Contains(sLow, term):
			score += 25
		case strings.Contains(dLow, term):
			score += 15
		}
	}
	return score
}

func truncateDesc(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if maxLen <= 0 || len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}
