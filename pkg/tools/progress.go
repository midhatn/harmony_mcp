package tools

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProgressFunc reports live tool execution progress to the active MCP session.
type ProgressFunc func(progress, total float64, message string)

type progressCtxKey struct{}

// WithProgress attaches a progress reporter callback to ctx.
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressCtxKey{}, fn)
}

// ReportProgress emits an MCP notifications/progress update if the caller supplied a progressToken.
func ReportProgress(ctx context.Context, progress, total float64, message string) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(progressCtxKey{}).(ProgressFunc); ok && fn != nil {
		fn(progress, total, message)
	}
}

func attachRequestProgress(ctx context.Context, req *mcp.CallToolRequest) context.Context {
	if req == nil || req.Session == nil || req.Params == nil {
		return ctx
	}
	tok := req.Params.GetProgressToken()
	if tok == nil {
		return ctx
	}
	sess := req.Session
	return WithProgress(ctx, func(progress, total float64, message string) {
		_ = sess.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: tok,
			Progress:      progress,
			Total:         total,
			Message:       message,
		})
	})
}

// ClientNameFromContext resolves the authenticated MCP client display name for the overlay pill.
func ClientNameFromContext(ctx context.Context) string {
	if ti := mcpauth.TokenInfoFromContext(ctx); ti != nil && ti.Extra != nil {
		if name, ok := ti.Extra["client_name"].(string); ok {
			name = strings.TrimSpace(name)
			if name != "" {
				if len(name) > 22 {
					name = name[:22]
				}
				return name
			}
		}
	}
	return "Harmony"
}

// ExecutionTracker tracks all in-flight tool executions so POST /api/v1/control cancel_all
// can immediately abort running commands and GUI batches.
type ExecutionTracker struct {
	mu            sync.Mutex
	nextID        atomic.Uint64
	active        map[uint64]context.CancelFunc
	onCountChange func(count int)
}

// NewExecutionTracker constructs an ExecutionTracker.
func NewExecutionTracker() *ExecutionTracker {
	return &ExecutionTracker{
		active: make(map[uint64]context.CancelFunc),
	}
}

// SetOnCountChange registers an optional callback invoked whenever active job count changes.
func (t *ExecutionTracker) SetOnCountChange(fn func(count int)) {
	t.mu.Lock()
	t.onCountChange = fn
	t.mu.Unlock()
}

// Start wraps ctx in a tracked child context that can be cancelled globally via CancelAll.
func (t *ExecutionTracker) Start(ctx context.Context) (context.Context, func()) {
	if t == nil {
		return ctx, func() {}
	}
	child, cancel := context.WithCancel(ctx)
	id := t.nextID.Add(1)

	t.mu.Lock()
	t.active[id] = cancel
	count := len(t.active)
	cb := t.onCountChange
	t.mu.Unlock()
	if cb != nil {
		cb(count)
	}

	var once sync.Once
	done := func() {
		once.Do(func() {
			cancel()
			t.mu.Lock()
			delete(t.active, id)
			c := len(t.active)
			doneCb := t.onCountChange
			t.mu.Unlock()
			if doneCb != nil {
				doneCb(c)
			}
		})
	}
	return child, done
}

// CancelAll cancels every currently running tool invocation and returns how many were cancelled.
func (t *ExecutionTracker) CancelAll() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(t.active))
	for _, fn := range t.active {
		cancels = append(cancels, fn)
	}
	t.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	return len(cancels)
}

// ActiveCount returns the number of currently running tool invocations.
func (t *ExecutionTracker) ActiveCount() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.active)
}
