package postgres_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"go.vipengele.org/postgres"
)

func ExampleConnect() {
	cfg := postgres.Config{
		Pooled:     "postgres://app@pooler.invalid:6432/app?sslmode=verify-full",
		Direct:     "postgres://app@db.invalid:5432/app?sslmode=verify-full",
		PooledPool: postgres.PoolConfig{MaxConns: 10, MinConns: 0},
	}

	ctx := context.Background()

	// With a floor of 0 nothing is dialled, so no server is needed.
	pool, err := postgres.Connect(ctx, cfg, postgres.Pooled)
	if err != nil {
		fmt.Println(err)

		return
	}
	defer pool.Close()

	fmt.Println(pool.Config().MaxConns, pool.Config().MinConns, pool.Stat().TotalConns())
	// Output: 10 0 0
}

func ExampleConnect_directRole() {
	cfg := postgres.Config{Pooled: "postgres://app@pooler.invalid:6432/app?sslmode=verify-full"}

	_, err := postgres.Connect(context.Background(), cfg, postgres.Direct)

	var cerr *postgres.ConfigError

	fmt.Println(errors.As(err, &cerr), cerr.Role, cerr.Field)
	// Output: true direct Direct
}

func ExampleConfig_ConnConfig() {
	cfg := postgres.Config{Direct: "postgres://app@db.invalid:5432/app?sslmode=verify-full"}

	// The Direct URL serves the pooled role when no Pooled URL is set.
	cc, err := cfg.ConnConfig(postgres.Pooled)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(cc.Host, cc.Port, cc.DefaultQueryExecMode == pgx.QueryExecModeCacheDescribe)
	// Output: db.invalid 5432 true
}

func ExampleInTx() {
	// transfer runs both updates in one transaction, which commits when it returns nil.
	transfer := func(ctx context.Context, pool *pgxpool.Pool) error {
		return postgres.InTx(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE account SET balance = balance - 10 WHERE id = 1`); err != nil {
				return err
			}

			_, err := tx.Exec(ctx, `UPDATE account SET balance = balance + 10 WHERE id = 2`)

			return err
		})
	}

	_ = transfer
}

func ExampleConnect_stdlib() {
	cfg := postgres.Config{Direct: "postgres://app@db.invalid:5432/app?sslmode=verify-full"}

	pool, err := postgres.Connect(context.Background(), cfg, postgres.Pooled)
	if err != nil {
		fmt.Println(err)

		return
	}
	defer pool.Close()

	// The *sql.DB borrows the pool's connections and dials nothing until a query runs.
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()

	fmt.Println(db.Stats().OpenConnections)
	// Output: 0
}
