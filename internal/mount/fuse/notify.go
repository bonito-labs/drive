package fuse

import (
	"sync"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// queue hands events to the one goroutine that may call into the kernel. push
// never blocks, so it is safe from inside a request handler.
type queue struct {
	mu      sync.Mutex
	pending map[fsys.Event]struct{}
	order   []fsys.Event
	limit   int
	wake    chan struct{}
}

func newQueue(limit int) *queue {
	return &queue{pending: map[fsys.Event]struct{}{}, limit: limit, wake: make(chan struct{}, 1)}
}

// push reports false when the queue is full and the event is lost; the
// kernel's cache timeout then bounds how long the old state shows.
func (q *queue) push(ev fsys.Event) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.pending[ev]; ok {
		return true
	}
	if len(q.order) >= q.limit {
		return false
	}
	q.pending[ev] = struct{}{}
	q.order = append(q.order, ev)
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *queue) take() []fsys.Event {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch := q.order
	q.order = nil
	clear(q.pending)
	return batch
}
