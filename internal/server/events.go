package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// ControlEvent is a real-time JSON payload streamed over GET /api/v1/events SSE.
type ControlEvent struct {
	Type       string    `json:"type"`
	Paused     *bool     `json:"paused,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Label      string    `json:"label,omitempty"`
	ActiveJobs *int      `json:"active_jobs,omitempty"`
	Cancelled  *int      `json:"cancelled,omitempty"`
	Version    string    `json:"version,omitempty"`
	Timestamp  time.Time `json:"ts"`
}

// EventBroker fans out live server control & activity events to connected Bearer SSE clients.
type EventBroker struct {
	mu   sync.RWMutex
	subs map[chan ControlEvent]struct{}
}

// NewEventBroker creates a new SSE EventBroker.
func NewEventBroker() *EventBroker {
	return &EventBroker{
		subs: make(map[chan ControlEvent]struct{}),
	}
}

// Subscribe registers a new SSE listener channel and returns its unsubscribe function.
func (b *EventBroker) Subscribe() (<-chan ControlEvent, func()) {
	ch := make(chan ControlEvent, 32)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish sends an event to all active SSE subscribers without blocking slow clients.
func (b *EventBroker) Publish(ev ControlEvent) {
	if b == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	b.mu.RLock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.RUnlock()
}

// PublishPause broadcasts a kill-switch pause/resume state change.
func (b *EventBroker) PublishPause(paused bool) {
	p := paused
	b.Publish(ControlEvent{Type: "pause_changed", Paused: &p})
}

// PublishActivity broadcasts the active tool invocation label.
func (b *EventBroker) PublishActivity(toolName, label string) {
	b.Publish(ControlEvent{Type: "activity", Tool: toolName, Label: label})
}

// PublishActiveJobs broadcasts the current count of in-flight tool executions.
func (b *EventBroker) PublishActiveJobs(count int) {
	c := count
	b.Publish(ControlEvent{Type: "active_jobs", ActiveJobs: &c})
}

// PublishCancelledAll broadcasts that cancel_all aborted active jobs.
func (b *EventBroker) PublishCancelledAll(cancelled int) {
	c := cancelled
	b.Publish(ControlEvent{Type: "cancelled_all", Cancelled: &c})
}

// ServeSSE serves a Bearer-authenticated Server-Sent Events stream for Harmony Android sync.
func (b *EventBroker) ServeSSE(w http.ResponseWriter, r *http.Request, pol *policy.Engine, tracker *tools.ExecutionTracker) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(ev ControlEvent) error {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	paused := pol != nil && pol.Paused()
	active := tracker.ActiveCount()
	_ = writeEvent(ControlEvent{
		Type:       "connected",
		Paused:     &paused,
		ActiveJobs: &active,
		Version:    Version,
		Timestamp:  time.Now().UTC(),
	})

	ch, unsub := b.Subscribe()
	defer unsub()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeEvent(ev); err != nil {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
