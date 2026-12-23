package platform

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

// connCounter is a pgx tracer that knows which connections have been acquired
// and not released.
type connCounter struct {
	mu   sync.Mutex
	held map[*pgx.Conn]*pgxpool.Pool
}

// CountPoolConns makes a pool opened from cfg count its connections. It keeps a tracer cfg already has.
// Call it before the pool is opened. A pool that is already open counts nothing.
func CountPoolConns(cfg *pgxpool.Config) {
	counter := &connCounter{held: map[*pgx.Conn]*pgxpool.Pool{}}
	if cfg.ConnConfig.Tracer == nil {
		cfg.ConnConfig.Tracer = counter
		return
	}
	cfg.ConnConfig.Tracer = multitracer.New(cfg.ConnConfig.Tracer, counter)
}

// connCounterOf returns the counter in pool's config, or nil.
func connCounterOf(pool *pgxpool.Pool) *connCounter {
	return findConnCounter(pool.Config().ConnConfig.Tracer)
}

// findConnCounter returns the counter that tracer is or combines, or nil.
func findConnCounter(tracer pgx.QueryTracer) *connCounter {
	switch t := tracer.(type) {
	case *connCounter:
		return t
	case *multitracer.Tracer:
		for _, part := range t.QueryTracers {
			if c := findConnCounter(part); c != nil {
				return c
			}
		}
	}
	return nil
}

// heldFrom returns how many of pool's connections are acquired and not released.
func (c *connCounter) heldFrom(pool *pgxpool.Pool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range c.held {
		if p == pool {
			n++
		}
	}
	return n
}

func (c *connCounter) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (c *connCounter) TraceAcquireEnd(_ context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Err != nil || data.Conn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held[data.Conn] = pool
}

func (c *connCounter) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, data.Conn)
}

// TraceQueryStart does nothing. A pgx tracer needs it.
func (c *connCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// TraceQueryEnd does nothing. A pgx tracer needs it.
func (c *connCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
