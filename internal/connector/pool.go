package connector

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// PoolConfig configures a Pool.
type PoolConfig struct {
	Client      *Client
	Connections []string
	// NewAdapter builds the Adapter of one connection.
	NewAdapter     func(connectionID string) (Adapter, error)
	PollInterval   time.Duration
	ClaimTTL       time.Duration
	AttemptTimeout time.Duration
	Now            func() time.Time
	Logf           func(format string, args ...any)
}

// Pool runs one Worker per connection, each on its own goroutine with its own
// rate limiter and circuit breaker.
type Pool struct {
	workers []*Worker
}

// NewPool builds the workers of cfg.Connections.
func NewPool(cfg PoolConfig) (*Pool, error) {
	if len(cfg.Connections) == 0 || cfg.NewAdapter == nil {
		return nil, errors.New("connector: a pool needs at least one connection and an adapter factory")
	}
	p := &Pool{}
	seen := map[string]bool{}
	for _, id := range cfg.Connections {
		if seen[id] {
			return nil, fmt.Errorf("connector: connection %q listed twice", id)
		}
		seen[id] = true
		a, err := cfg.NewAdapter(id)
		if err != nil {
			return nil, fmt.Errorf("connector: adapter for %s: %w", id, err)
		}
		w, err := NewWorker(WorkerConfig{ConnectionID: id, Client: cfg.Client, Adapter: a, PollInterval: cfg.PollInterval,
			ClaimTTL: cfg.ClaimTTL, AttemptTimeout: cfg.AttemptTimeout, Now: cfg.Now, Logf: cfg.Logf})
		if err != nil {
			return nil, err
		}
		p.workers = append(p.workers, w)
	}
	return p, nil
}

// Workers returns the pool's workers in connection order.
func (p *Pool) Workers() []*Worker { return append([]*Worker(nil), p.workers...) }

// Run runs every worker until ctx ends and returns once all have stopped.
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, w := range p.workers {
		wg.Add(1)
		go func() { defer wg.Done(); w.Run(ctx) }()
	}
	wg.Wait()
}
