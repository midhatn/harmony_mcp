package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// ControlEvent is a real-time JSON payload streamed over GET /api/v1/events SSE.
type ControlEvent struct {
	ID         uint64    `json:"id,omitempty"`
	Type       string    `json:"type"`
	Paused     *bool     `json:"paused,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Label      string    `json:"label,omitempty"`
	ActiveJobs *int      `json:"active_jobs,omitempty"`
	Cancelled  *int      `json:"cancelled,omitempty"`
	Version    string    `json:"version,omitempty"`
	Timestamp  time.Time `json:"ts"`
}

const (
	maxSSESubscribers = 32
	sseReplayCapacity = 64
)

// EventBroker fans out live server control & activity events to connected Bearer SSE clients
// and keeps a small bounded replay ring buffer for Last-Event-ID reconnection resumption.
type EventBroker struct {
	mu      sync.RWMutex
	subs    map[chan ControlEvent]struct{}
	maxSubs int
	nextSeq uint64
	history []ControlEvent
}

// NewEventBroker creates a new SSE EventBroker with a bounded subscriber cap.
func NewEventBroker() *EventBroker {
	return &EventBroker{
		subs:    make(map[chan ControlEvent]struct{}),
		maxSubs: maxSSESubscribers,
		history: make([]ControlEvent, 0, sseReplayCapacity),
	}
}

// TrySubscribe registers a new SSE listener channel if under the subscriber cap.
func (b *EventBroker) TrySubscribe() (<-chan ControlEvent, func(), bool) {
	ch, unsub, _, ok := b.trySubscribeWithReplay(0)
	return ch, unsub, ok
}

func (b *EventBroker) trySubscribeWithReplay(lastEventID uint64) (<-chan ControlEvent, func(), []ControlEvent, bool) {
	b.mu.Lock()
	limit := b.maxSubs
	if limit <= 0 {
		limit = maxSSESubscribers
	}
	if len(b.subs) >= limit {
		b.mu.Unlock()
		return nil, nil, nil, false
	}
	var replay []ControlEvent
	if lastEventID > 0 && len(b.history) > 0 {
		for _, ev := range b.history {
			if ev.ID > lastEventID {
				replay = append(replay, ev)
			}
		}
	}
	ch := make(chan ControlEvent, 32)
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}, replay, true
}

// Subscribe registers a new SSE listener channel and returns its unsubscribe function.
func (b *EventBroker) Subscribe() (<-chan ControlEvent, func()) {
	ch, unsub, ok := b.TrySubscribe()
	if !ok {
		closedCh := make(chan ControlEvent)
		close(closedCh)
		return closedCh, func() {}
	}
	return ch, unsub
}

// Publish sends an event to all active SSE subscribers without blocking slow clients.
func (b *EventBroker) Publish(ev ControlEvent) {
	if b == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	b.mu.Lock()
	b.nextSeq++
	ev.ID = b.nextSeq
	if len(b.history) >= sseReplayCapacity {
		copy(b.history, b.history[1:])
		b.history[len(b.history)-1] = ev
	} else {
		b.history = append(b.history, ev)
	}
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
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

	var lastEventID uint64
	if rawLast := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawLast != "" {
		if parsed, err := strconv.ParseUint(rawLast, 10, 64); err == nil {
			lastEventID = parsed
		}
	}

	// Subscribe BEFORE capturing initial state snapshot so no pause/cancel event can be missed.
	ch, unsub, replay, subscribed := b.trySubscribeWithReplay(lastEventID)
	if !subscribed {
		http.Error(w, "too many active SSE subscribers", http.StatusServiceUnavailable)
		return
	}
	defer unsub()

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
		if ev.ID > 0 {
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, raw); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, raw); err != nil {
				return err
			}
		}
		flusher.Flush()
		return nil
	}

	paused := pol != nil && pol.Paused()
	active := tracker.ActiveCount()
	if err := writeEvent(ControlEvent{
		Type:       "connected",
		Paused:     &paused,
		ActiveJobs: &active,
		Version:    Version,
		Timestamp:  time.Now().UTC(),
	}); err != nil {
		return
	}
	for _, missed := range replay {
		if err := writeEvent(missed); err != nil {
			return
		}
	}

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
