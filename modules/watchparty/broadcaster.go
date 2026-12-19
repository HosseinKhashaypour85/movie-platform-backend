package watchparty

import (
	"context"
	"sync"
)

type Broadcaster interface {
	Publish(ctx context.Context, roomID string, event []byte) error
	Subscribe(ctx context.Context, roomID string) (<-chan []byte, func(), error)
	Close() error
}

type inMemoryBroadcaster struct {
	mu       sync.RWMutex
	rooms    map[string]map[chan []byte]struct{}
	closed   bool
}

func NewInMemoryBroadcaster() *inMemoryBroadcaster {
	return &inMemoryBroadcaster{
		rooms: make(map[string]map[chan []byte]struct{}),
	}
}

func (b *inMemoryBroadcaster) Publish(ctx context.Context, roomID string, event []byte) error {
	b.mu.RLock()
	subscribers, ok := b.rooms[roomID]
	b.mu.RUnlock()
	if !ok {
		return nil
	}
	for ch := range subscribers {
		select {
		case ch <- event:
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	return nil
}

func (b *inMemoryBroadcaster) Subscribe(ctx context.Context, roomID string) (<-chan []byte, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, context.Canceled
	}
	if _, ok := b.rooms[roomID]; !ok {
		b.rooms[roomID] = make(map[chan []byte]struct{})
	}
	ch := make(chan []byte, 256)
	b.rooms[roomID][ch] = struct{}{}
	unsub := func() {
		b.mu.Lock()
		delete(b.rooms[roomID], ch)
		if len(b.rooms[roomID]) == 0 {
			delete(b.rooms, roomID)
		}
		b.mu.Unlock()
		close(ch)
	}
	return ch, unsub, nil
}

func (b *inMemoryBroadcaster) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for _, subs := range b.rooms {
		for ch := range subs {
			close(ch)
		}
	}
	b.rooms = nil
	return nil
}

type NoOpBroadcaster struct{}

func (NoOpBroadcaster) Publish(ctx context.Context, roomID string, event []byte) error { return nil }
func (NoOpBroadcaster) Subscribe(ctx context.Context, roomID string) (<-chan []byte, func(), error) {
	ch := make(chan []byte)
	close(ch)
	return ch, func() {}, nil
}
func (NoOpBroadcaster) Close() error { return nil }

var _ Broadcaster = (*inMemoryBroadcaster)(nil)
var _ Broadcaster = (*NoOpBroadcaster)(nil)
