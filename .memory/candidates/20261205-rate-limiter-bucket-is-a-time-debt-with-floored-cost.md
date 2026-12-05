---
about: "The rate limiter's bucket is a time debt (GCRA) with a per-permit cost rounded down to a nanosecond, and its arithmetic saturates, and a Period and Burst whose full refill time saturates are refused at construction"
saw:
  - source/resilience/ratelimit_bucket.go
  - source/resilience/ratelimit.go
  - source/resilience/ratelimit_bucket_internal_test.go
---

- `bucket` (`source/resilience/ratelimit_bucket.go`) keeps one instant, `theoretical`, when every permit
  taken has been paid back; the level is derived from `clock.Now()`, so there is no timer and
  `clocktest.Manual.Pending()` counts only callers inside `Sleep`.
- `cost` rounds `n*period/permits` down (128-bit via `math/bits`). Rounding up makes 3 permits per second
  charge 1.000000002s for three single calls and refuse the third; rounding down is what
  `TestBucketAdmitsItsPermitsWhenThePeriodDoesNotDivide` pins.
- Durations saturate at `math.MaxInt64` (`saturated`). `NewRateLimiter` rejects a Period and Burst whose
  full-bucket refill time (`bucket.limit`) saturates, because `reserve` compares the total debt with
  `limit` and a saturated limit would make every wait zero.
- `reserve` takes the permits even when the caller must wait, so later callers queue behind; `release`
  (a cancelled wait) lowers the debt, never below zero, and callers already queued keep their waits.
