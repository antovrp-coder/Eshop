package concurrency

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestPoolAndFanOutFanIn(t *testing.T) {
	ctx := context.Background()
	pool := NewPool(ctx, 4, 16)

	var count atomic.Int32
	done := make(chan struct{}, 5)
	for i := 0; i < 5; i++ {
		if err := pool.Submit(func(ctx context.Context) error {
			count.Add(1)
			done <- struct{}{}
			return nil
		}); err != nil {
			t.Fatalf("submit failed: %v", err)
		}
	}
	for i := 0; i < 5; i++ {
		<-done
	}
	pool.Stop()

	if count.Load() != 5 {
		t.Fatalf("count = %d, want 5", count.Load())
	}

	out, errs := FanOutFanIn(ctx, []int{2, 4, 6}, func(ctx context.Context, n int) (int, error) {
		return n * n, nil
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("unexpected error at %d: %v", i, err)
		}
	}
	if out[0] != 4 || out[1] != 16 || out[2] != 36 {
		t.Fatalf("unexpected FanOutFanIn output: %v", out)
	}
}
