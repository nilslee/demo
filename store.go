package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store holds the visit count.
type Store interface {
	// Add adds n visits and returns the new total.
	Add(ctx context.Context, n int64) (int64, error)
	// Total returns the total, with the visits of every pod that has flushed.
	Total(ctx context.Context) (int64, error)
	Ping(ctx context.Context) error
}

type pgStore struct{ pool *pgxpool.Pool }

func (s pgStore) Add(ctx context.Context, n int64) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, "UPDATE visits SET count = count + $1 WHERE id = 1 RETURNING count", n).Scan(&total)
	return total, err
}

func (s pgStore) Total(ctx context.Context) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, "SELECT count FROM visits WHERE id = 1").Scan(&total)
	return total, err
}

func (s pgStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
