// Package workqueue dispatches leased jobs without buffering claimed work.
package workqueue

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"
)

// Concurrency reads a bounded process-wide worker setting.
func Concurrency(key string, fallback int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 2 || n > 256 {
		return 0, fmt.Errorf("%s must be between 2 and 256", key)
	}
	return n, nil
}

type Lane int

const (
	Any Lane = iota
	Paging
	Background
)

type Pool[T any] struct {
	Slots   int
	Poll    time.Duration
	Log     *slog.Logger
	Claim   func(context.Context, int, Lane) ([]T, error)
	Process func(context.Context, T)
}

// Once runs one bounded wave, primarily for callers draining queues by hand.
func (p Pool[T]) Once(ctx context.Context) (int, error) {
	items, err := p.Claim(ctx, p.Slots, Any)
	if err != nil {
		return 0, err
	}
	var wg sync.WaitGroup
	for _, item := range items {
		wg.Go(func() { p.Process(ctx, item) })
	}
	wg.Wait()
	return len(items), nil
}

// Run keeps independent capacity for both classes. A completion immediately
// frees a slot, even if every other job is blocked. LISTEN is only a hint.
func (p Pool[T]) Run(ctx context.Context, wake <-chan struct{}) error {
	if p.Slots == 1 {
		p.runLane(ctx, Any, 1, wake)
		return ctx.Err()
	}
	bg := max(1, p.Slots/3)
	fastWake, slowWake := make(chan struct{}, 1), make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Go(func() { p.runLane(ctx, Paging, p.Slots-bg, fastWake) })
	wg.Go(func() { p.runLane(ctx, Background, bg, slowWake) })
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		case <-wake:
			select {
			case fastWake <- struct{}{}:
			default:
			}
			select {
			case slowWake <- struct{}{}:
			default:
			}
		}
	}
}

func (p Pool[T]) runLane(ctx context.Context, lane Lane, slots int, wake <-chan struct{}) {
	tick := time.NewTicker(p.Poll)
	defer tick.Stop()
	finished := make(chan struct{}, slots)
	active := 0
	for ctx.Err() == nil {
		if active < slots {
			items, err := p.Claim(ctx, slots-active, lane)
			if err != nil && ctx.Err() == nil {
				p.Log.Error("claim jobs", "lane", lane, "err", err)
			}
			for _, item := range items {
				active++
				go func() { p.Process(ctx, item); finished <- struct{}{} }()
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-wake:
		case <-finished:
			active--
		}
	}
	for ; active > 0; active-- {
		<-finished
	}
}
