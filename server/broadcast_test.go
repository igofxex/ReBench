package server

import (
	"sync"
	"testing"
	"time"

	"rebench/db"
)

func TestBroadcasterPubSubAndSlowDrop(t *testing.T) {
	bc := NewBroadcaster()

	ch1, unsub1 := bc.Subscribe(42)
	defer unsub1()
	ch2, unsub2 := bc.Subscribe(42)
	defer unsub2()
	chOther, unsubOther := bc.Subscribe(99)
	defer unsubOther()

	// Publish 300 events (exceeds buffer 256) without blocking.
	done := make(chan struct{})
	go func() {
		for i := 1; i <= 300; i++ {
			bc.Publish(42, db.Activity{ID: int64(i), TaskID: 42, Kind: "text"})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on slow consumer")
	}

	if len(ch1) != 256 || len(ch2) != 256 {
		t.Fatalf("expected 256 buffered events, got ch1=%d ch2=%d", len(ch1), len(ch2))
	}
	if len(chOther) != 0 {
		t.Fatalf("expected 0 events on other task channel, got %d", len(chOther))
	}

	// Unsubscribe must be idempotent and safe under concurrent Publish.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 301; i <= 400; i++ {
			bc.Publish(42, db.Activity{ID: int64(i), TaskID: 42, Kind: "text"})
		}
	}()
	go func() {
		defer wg.Done()
		unsub1()
		unsub1()
	}()
	wg.Wait()
}
