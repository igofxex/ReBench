package server

import (
	"sync"

	"rebench/db"
)

// Broadcaster is a thread-safe per-task in-process pub/sub hub for live
// activity events. The Engine persists each event to PostgreSQL first and then
// publishes it here so storage and SSE streams share a single source of truth.
type Broadcaster struct {
	mu   sync.Mutex
	subs map[int64]map[chan db.Activity]struct{}
}

// NewBroadcaster constructs a new per-task activity Broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{
		subs: make(map[int64]map[chan db.Activity]struct{}),
	}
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
