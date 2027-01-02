# Changelog

## v0.2.3 - 2027-01-02

### Other changes

- **deps:** bump github.com/jackc/pgx/v5 from 5.13.0 to 5.14.0 in /source/postgres (#891) (7a00c0f)

## v0.2.2 - 2026-12-30

### Fixes

- **host:** report a failure joined with a stop request or a cancellation (#860) (550debb)

## v0.2.1 - 2026-12-26

### Fixes

- **postgres:** poll for the migration lock instead of blocking on it (#829) (36a3dc4)

## v0.2.0 - 2026-12-22

### Features

- **telemetry:** wire Postgres to telemetry through a nested adapter module (#560) (ba650cc)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)

## v0.1.1 - 2026-12-19

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)

## v0.1.0 - 2026-12-16

### Features

- **postgres:** add the forward migration runner (#414) (6e96abc)
- **postgres:** add the project with pooled and direct connections and a transaction helper (#391) (e7a6d4d)
