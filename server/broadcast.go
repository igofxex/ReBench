package server

import (
	"sync"
	"time"

	"rebench/agent"
	"rebench/db"
)

// LiveToolStep tracks one in-flight or completed tool call during a live chat turn.
type LiveToolStep struct {
	ToolUseID string `json:"tool_use_id"`
	Tool      string `json:"tool"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail,omitempty"`
	Output    string `json:"output,omitempty"`
	Status    string `json:"status"` // running | ok | error
	IsError   bool   `json:"is_error,omitempty"`
}

// LiveChatSnapshot captures the in-progress thinking, text, and tool steps for an
// active MainAgent or ClaudeCode turn so page reloads or tab switches restore live state.
type LiveChatSnapshot struct {
	TaskID        int64          `json:"task_id"`
	Worker        string         `json:"worker"`
	Busy          bool           `json:"busy"`
	Turn          int            `json:"turn"`
	Phase         string         `json:"phase"` // thinking | tool | text | retrying | idle
	StatusMessage string         `json:"status_message,omitempty"`
	Retrying      bool           `json:"retrying,omitempty"`
	RetryAttempt  int            `json:"retry_attempt,omitempty"`
	Thinking      string         `json:"thinking,omitempty"`
	Text          string         `json:"text,omitempty"`
	Tools         []LiveToolStep `json:"tools,omitempty"`
	StartedAt     int64          `json:"started_at"`
	UpdatedAt     int64          `json:"updated_at"`
}

type liveKey struct {
	taskID int64
	worker string
}

// Broadcaster is a thread-safe per-task in-process pub/sub hub for live
// activity events and ephemeral streaming progress updates.
type Broadcaster struct {
	mu         sync.Mutex
	subs       map[int64]map[chan db.Activity]struct{}
	streamSubs map[int64]map[chan agent.StreamProgress]struct{}
	liveRuns   map[liveKey]*LiveChatSnapshot
}

// NewBroadcaster constructs a new per-task activity Broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{
		subs:       make(map[int64]map[chan db.Activity]struct{}),
		streamSubs: make(map[int64]map[chan agent.StreamProgress]struct{}),
		liveRuns:   make(map[liveKey]*LiveChatSnapshot),
	}
}

// SubscribeStream registers a buffered channel for ephemeral StreamProgress events.
func (b *Broadcaster) SubscribeStream(taskID int64) (<-chan agent.StreamProgress, func()) {
	ch := make(chan agent.StreamProgress, 256)
	b.mu.Lock()
	if b.streamSubs == nil {
		b.streamSubs = make(map[int64]map[chan agent.StreamProgress]struct{})
	}
	if b.streamSubs[taskID] == nil {
		b.streamSubs[taskID] = make(map[chan agent.StreamProgress]struct{})
	}
	b.streamSubs[taskID][ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if m := b.streamSubs[taskID]; m != nil {
				delete(m, ch)
				if len(m) == 0 {
					delete(b.streamSubs, taskID)
				}
			}
			b.mu.Unlock()
			close(ch)
		})
	}
}

// StartLiveChat initializes an active LiveChatSnapshot for (taskID, worker).
func (b *Broadcaster) StartLiveChat(taskID int64, worker string) {
	now := time.Now().UnixMilli()
	b.mu.Lock()
	if b.liveRuns == nil {
		b.liveRuns = make(map[liveKey]*LiveChatSnapshot)
	}
	b.liveRuns[liveKey{taskID: taskID, worker: worker}] = &LiveChatSnapshot{
		TaskID:    taskID,
		Worker:    worker,
		Busy:      true,
		Turn:      1,
		Phase:     "thinking",
		StartedAt: now,
		UpdatedAt: now,
	}
	b.mu.Unlock()
}

// FinishLiveChat marks (taskID, worker) inactive and returns a copy of its steps snapshot.
func (b *Broadcaster) FinishLiveChat(taskID int64, worker string) *LiveChatSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := liveKey{taskID: taskID, worker: worker}
	snap := b.liveRuns[k]
	if snap == nil {
		return nil
	}
	snap.Busy = false
	snap.Phase = "idle"
	snap.UpdatedAt = time.Now().UnixMilli()
	cp := *snap
	cp.Tools = append([]LiveToolStep(nil), snap.Tools...)
	delete(b.liveRuns, k)
	return &cp
}

// GetLiveChat returns a copy of the active LiveChatSnapshot for (taskID, worker), or nil.
func (b *Broadcaster) GetLiveChat(taskID int64, worker string) *LiveChatSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := b.liveRuns[liveKey{taskID: taskID, worker: worker}]
	if snap == nil {
		return nil
	}
	cp := *snap
	cp.Tools = append([]LiveToolStep(nil), snap.Tools...)
	return &cp
}

// PublishStream updates the live chat snapshot (when active) and fans out ev to stream subscribers.
func (b *Broadcaster) PublishStream(taskID int64, ev agent.StreamProgress) {
	b.mu.Lock()
	if snap := b.liveRuns[liveKey{taskID: taskID, worker: ev.Worker}]; snap != nil {
		snap.UpdatedAt = time.Now().UnixMilli()
		switch ev.Kind {
		case "turn_start":
			snap.Turn = ev.Turn
			snap.Phase = "thinking"
			snap.Retrying = false
			snap.RetryAttempt = 0
			snap.StatusMessage = ""
			snap.Text = ""
			if ev.Turn > 1 && snap.Thinking != "" {
				snap.Thinking += "\n"
			}
		case "retry":
			snap.Retrying = true
			snap.RetryAttempt = ev.RetryAttempt
			msg := ev.StatusMessage
			if msg == "" {
				msg = ev.Summary
			}
			snap.StatusMessage = msg
			snap.Phase = "retrying"
		case "status":
			msg := ev.StatusMessage
			if msg == "" {
				msg = ev.Summary
			}
			snap.StatusMessage = msg
		case "tool_progress":
			snap.Retrying = false
			snap.RetryAttempt = 0
			msg := ev.Summary
			if msg == "" {
				msg = ev.StatusMessage
			}
			snap.StatusMessage = msg
			snap.Phase = "tool"
		case "cancelled":
			snap.Retrying = false
			snap.RetryAttempt = 0
			snap.Busy = false
			snap.Phase = "idle"
			msg := ev.StatusMessage
			if msg == "" {
				msg = ev.Summary
			}
			snap.StatusMessage = msg
		case "thinking_delta":
			snap.Retrying = false
			snap.RetryAttempt = 0
			snap.StatusMessage = ""
			snap.Phase = "thinking"
			snap.Thinking += ev.Text
			if len(snap.Thinking) > 32*1024 {
				snap.Thinking = snap.Thinking[len(snap.Thinking)-32*1024:]
			}
		case "text_delta":
			snap.Retrying = false
			snap.RetryAttempt = 0
			snap.StatusMessage = ""
			snap.Phase = "text"
			snap.Text += ev.Text
			if len(snap.Text) > 32*1024 {
				snap.Text = snap.Text[len(snap.Text)-32*1024:]
			}
		case "tool_use":
			snap.Retrying = false
			snap.RetryAttempt = 0
			snap.StatusMessage = ""
			snap.Phase = "tool"
			snap.Tools = append(snap.Tools, LiveToolStep{
				ToolUseID: ev.ToolUseID,
				Tool:      ev.Tool,
				Summary:   ev.Summary,
				Detail:    ev.Detail,
				Status:    "running",
			})
		case "tool_result":
			status := "ok"
			if ev.IsError {
				status = "error"
			}
			matched := false
			for i := len(snap.Tools) - 1; i >= 0; i-- {
				if (ev.ToolUseID != "" && snap.Tools[i].ToolUseID == ev.ToolUseID) ||
					(ev.ToolUseID == "" && snap.Tools[i].Tool == ev.Tool && snap.Tools[i].Status == "running") {
					snap.Tools[i].Status = status
					snap.Tools[i].IsError = ev.IsError
					outPreview := ev.Detail
					if len(outPreview) > 8192 {
						outPreview = outPreview[:8192] + "\n...[truncated]"
					}
					snap.Tools[i].Output = outPreview
					matched = true
					break
				}
			}
			if !matched {
				snap.Tools = append(snap.Tools, LiveToolStep{
					ToolUseID: ev.ToolUseID,
					Tool:      ev.Tool,
					Summary:   ev.Summary,
					Output:    ev.Detail,
					Status:    status,
					IsError:   ev.IsError,
				})
			}
			snap.Phase = "thinking"
		}
	}
	for ch := range b.streamSubs[taskID] {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
}

// Subscribe registers a buffered subscriber channel (capacity 256) for taskID
// and returns the receive-only channel along with an idempotent unsubscribe func.
func (b *Broadcaster) Subscribe(taskID int64) (<-chan db.Activity, func()) {
	ch := make(chan db.Activity, 256)
	b.mu.Lock()
	if b.subs[taskID] == nil {
		b.subs[taskID] = make(map[chan db.Activity]struct{})
	}
	b.subs[taskID][ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if m := b.subs[taskID]; m != nil {
				delete(m, ch)
				if len(m) == 0 {
					delete(b.subs, taskID)
				}
			}
			b.mu.Unlock()
			close(ch)
		})
	}
}

// Publish fans out an activity event to all subscribers of taskID without
// blocking. Slow consumers drop frames and recover via Last-Event-ID replay.
func (b *Broadcaster) Publish(taskID int64, a db.Activity) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[taskID] {
		select {
		case ch <- a:
		default:
		}
	}
}
