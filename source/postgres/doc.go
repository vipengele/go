// Package postgres gives a service connections to a Postgres database over pgx.
//
// A database has two endpoints, the pooled one, reached through a connection pooler that shares
// server connections between clients, and the direct one, which gives each client its own server
// connection. The pooled endpoint carries application traffic; the direct endpoint carries what
// needs a real session. A pool is a *pgxpool.Pool, which the caller owns and closes.
package postgres
