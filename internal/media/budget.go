package media

import (
	"context"
	"sync"
)

// Budget caps the memory that uploads and downloads may hold at once. A request
// asks for what it will use and waits, or gives up with its context, until
// there is room.
type Budget struct {
	mu   sync.Mutex
	free int64
	max  int64
	wake chan struct{}
}

func NewBudget(bytes int64) *Budget {
	return &Budget{free: bytes, max: bytes, wake: make(chan struct{})}
}

// Acquire reserves n bytes. The returned func gives them back; it is safe to call twice.
func (b *Budget) Acquire(ctx context.Context, n int64) (release func(), err error) {
	if n > b.max {
		return nil, ErrTooBig
	}
	for {
		b.mu.Lock()
		if b.free >= n {
			b.free -= n
			b.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					b.mu.Lock()
					b.free += n
					close(b.wake)
					b.wake = make(chan struct{})
					b.mu.Unlock()
				})
			}, nil
		}
		wake := b.wake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Free is how much is not reserved. For tests and logs.
func (b *Budget) Free() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.free
}
