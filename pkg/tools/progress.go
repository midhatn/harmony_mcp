// SPDX-License-Identifier: MIT

package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultProgressHeartbeatInterval is the default interval for emitting MCP
// notifications/progress heartbeats while long-running shell commands execute.
const DefaultProgressHeartbeatInterval = 30 * time.Second

// EffectiveProgressHeartbeatInterval returns d if positive, or DefaultProgressHeartbeatInterval (30s).
func EffectiveProgressHeartbeatInterval(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return DefaultProgressHeartbeatInterval
}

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
				runes := []rune(name)
				if len(runes) > 22 {
					name = string(runes[:22])
				}
				return name
			}
		}
	}
	return "Harmony"
}

// TaskStatus represents the MCP task lifecycle state for tracked command/tool executions.
type TaskStatus string

const (
	TaskStatusWorking   TaskStatus = "working"
	TaskStatusCompleted TaskStatus = "completed"
	TaskStatusFailed    TaskStatus = "failed"
	TaskStatusCancelled TaskStatus = "cancelled"
)

// TaskSnapshot is an immutable point-in-time view of a tracked MCP tool/command task.
type TaskSnapshot struct {
	TaskID        string     `json:"taskId"`
	Tool          string     `json:"tool,omitempty"`
	Status        TaskStatus `json:"status"`
	StatusMessage string     `json:"statusMessage,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	LastUpdatedAt time.Time  `json:"lastUpdatedAt"`
}

type trackedTask struct {
	snapshot TaskSnapshot
	cancel   context.CancelFunc
}

const maxRetainedFinishedTasks = 128

// ExecutionTracker tracks all in-flight and recent tool executions so both
// POST /api/v1/control cancel_all and MCP tasks/get + tasks/cancel can inspect
// and immediately abort running commands and GUI batches.
type ExecutionTracker struct {
	mu            sync.Mutex
	nextID        atomic.Uint64
	active        map[string]*trackedTask
	history       map[string]TaskSnapshot
	historyOrder  []string
	onCountChange func(count int)
	cleanups      []func()
}

// RegisterCleanup registers a shutdown hook invoked when ExecutionTracker.Close() is called
// (for example, terminating interactive shell sessions and removing temporary spill logs).
func (t *ExecutionTracker) RegisterCleanup(fn func()) {
	if t == nil || fn == nil {
		return
	}
	t.mu.Lock()
	t.cleanups = append(t.cleanups, fn)
	t.mu.Unlock()
}

// Close cancels all active tasks and invokes all registered shutdown cleanup hooks.
func (t *ExecutionTracker) Close() error {
	if t == nil {
		return nil
	}
	t.CancelAll()
	t.mu.Lock()
	fns := append([]func(){}, t.cleanups...)
	t.cleanups = nil
	t.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
	return nil
}

// NewExecutionTracker constructs an ExecutionTracker.
func NewExecutionTracker() *ExecutionTracker {
	return &ExecutionTracker{
		active:  make(map[string]*trackedTask),
		history: make(map[string]TaskSnapshot),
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
	_, child, finish := t.StartTask(ctx, "")
	return child, func() { finish(nil) }
}

// StartTask registers a named cancellable task for MCP tasks/get and tasks/cancel,
// returning its unique taskID, cancellable child context, and completion callback.
func (t *ExecutionTracker) StartTask(ctx context.Context, toolName string) (string, context.Context, func(err error)) {
	if t == nil {
		return "", ctx, func(error) {}
	}
	child, cancel := context.WithCancel(ctx)
	num := t.nextID.Add(1)
	taskID := fmt.Sprintf("task_%d", num)
	now := time.Now().UTC()

	entry := &trackedTask{
		snapshot: TaskSnapshot{
			TaskID:        taskID,
			Tool:          toolName,
			Status:        TaskStatusWorking,
			StatusMessage: "running",
			CreatedAt:     now,
			LastUpdatedAt: now,
		},
		cancel: cancel,
	}

	t.mu.Lock()
	t.active[taskID] = entry
	count := len(t.active)
	cb := t.onCountChange
	t.mu.Unlock()
	if cb != nil {
		cb(count)
	}

	var once sync.Once
	finish := func(runErr error) {
		once.Do(func() {
			cancel()
			doneAt := time.Now().UTC()

			t.mu.Lock()
			var snap TaskSnapshot
			if cur, ok := t.active[taskID]; ok {
				snap = cur.snapshot
				delete(t.active, taskID)
			} else if hist, ok := t.history[taskID]; ok {
				snap = hist
			} else {
				snap = entry.snapshot
			}
			// Preserve explicit cancelled state set via CancelTask / CancelAll.
			if snap.Status != TaskStatusCancelled {
				switch {
				case errors.Is(runErr, context.Canceled):
					snap.Status = TaskStatusCancelled
					snap.StatusMessage = "cancelled"
				case runErr != nil:
					snap.Status = TaskStatusFailed
					snap.StatusMessage = runErr.Error()
				default:
					snap.Status = TaskStatusCompleted
					snap.StatusMessage = "completed"
				}
				snap.LastUpdatedAt = doneAt
			}
			t.recordHistoryLocked(snap)
			c := len(t.active)
			doneCb := t.onCountChange
			t.mu.Unlock()
			if doneCb != nil {
				doneCb(c)
			}
		})
	}
	return taskID, child, finish
}

func (t *ExecutionTracker) recordHistoryLocked(snap TaskSnapshot) {
	if _, exists := t.history[snap.TaskID]; !exists {
		t.historyOrder = append(t.historyOrder, snap.TaskID)
	}
	t.history[snap.TaskID] = snap
	for len(t.historyOrder) > maxRetainedFinishedTasks {
		evict := t.historyOrder[0]
		t.historyOrder = t.historyOrder[1:]
		delete(t.history, evict)
	}
}

// UpdateTaskMessage updates the statusMessage of an active task (for progress reporting).
func (t *ExecutionTracker) UpdateTaskMessage(taskID, msg string) {
	if t == nil || taskID == "" || strings.TrimSpace(msg) == "" {
		return
	}
	t.mu.Lock()
	if cur, ok := t.active[taskID]; ok {
		cur.snapshot.StatusMessage = msg
		cur.snapshot.LastUpdatedAt = time.Now().UTC()
	}
	t.mu.Unlock()
}

// GetTask looks up an active or recently finished task by ID.
func (t *ExecutionTracker) GetTask(taskID string) (TaskSnapshot, bool) {
	if t == nil || strings.TrimSpace(taskID) == "" {
		return TaskSnapshot{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur, ok := t.active[taskID]; ok {
		return cur.snapshot, true
	}
	if hist, ok := t.history[taskID]; ok {
		return hist, true
	}
	return TaskSnapshot{}, false
}

// CancelTask cancels a specific active task by ID and returns its updated snapshot.
func (t *ExecutionTracker) CancelTask(taskID string) (TaskSnapshot, bool) {
	if t == nil || strings.TrimSpace(taskID) == "" {
		return TaskSnapshot{}, false
	}
	t.mu.Lock()
	cur, ok := t.active[taskID]
	if !ok {
		if hist, exists := t.history[taskID]; exists {
			t.mu.Unlock()
			return hist, true
		}
		t.mu.Unlock()
		return TaskSnapshot{}, false
	}
	cur.snapshot.Status = TaskStatusCancelled
	cur.snapshot.StatusMessage = "cancelled by client"
	cur.snapshot.LastUpdatedAt = time.Now().UTC()
	snap := cur.snapshot
	cancelFn := cur.cancel
	t.recordHistoryLocked(snap)
	t.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	return snap, true
}

// ListTasks returns snapshots of all currently active tasks followed by recently retained tasks.
func (t *ExecutionTracker) ListTasks() []TaskSnapshot {
	if t == nil {
		return []TaskSnapshot{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TaskSnapshot, 0, len(t.active)+len(t.historyOrder))
	seen := make(map[string]struct{}, len(t.active))
	for id, cur := range t.active {
		out = append(out, cur.snapshot)
		seen[id] = struct{}{}
	}
	for i := len(t.historyOrder) - 1; i >= 0; i-- {
		id := t.historyOrder[i]
		if _, isActive := seen[id]; isActive {
			continue
		}
		if snap, ok := t.history[id]; ok {
			out = append(out, snap)
		}
	}
	return out
}

// CancelAll cancels every currently running tool invocation and returns how many were cancelled.
func (t *ExecutionTracker) CancelAll() int {
	if t == nil {
		return 0
	}
	now := time.Now().UTC()
	t.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(t.active))
	for _, cur := range t.active {
		cur.snapshot.Status = TaskStatusCancelled
		cur.snapshot.StatusMessage = "cancelled via cancel_all"
		cur.snapshot.LastUpdatedAt = now
		t.recordHistoryLocked(cur.snapshot)
		cancels = append(cancels, cur.cancel)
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
