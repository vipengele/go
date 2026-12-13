---
name: rate-limiter-bucket-cost-rounds-down
kind: gotcha
description: The rate limiter bucket is a time debt whose per-permit cost rounds down to a nanosecond and whose arithmetic saturates; rounding up would refuse the third of three permits per second.
anchors:
  - path: source/resilience/ratelimit_bucket.go
    blob: aab13cfab8ad
confidence: verified
---

- `bucket` keeps one instant (`theoretical`) and derives its level from `clock.Now()`, so there is no timer
  and `clocktest.Manual.Pending()` counts only callers inside `Sleep`.
- `cost` (`source/resilience/ratelimit_bucket.go:64`) rounds `n*period/permits` down. Rounding up would make
  3 permits per second charge 1.000000002s for three single calls and refuse the third;
  `TestBucketAdmitsItsPermitsWhenThePeriodDoesNotDivide` pins this.
- Durations saturate at `math.MaxInt64` (`saturated`, `:13`; `addSaturating`, `:110`). `NewRateLimiter` rejects a
  Period and Burst whose full-refill time saturates, since `reserve` (`:79`) compares total debt with
  `limit` and a saturated limit would make every wait zero.
- `reserve` takes permits even when the caller must wait, so later callers queue behind; `release` (`:101`,
  a cancelled wait) lowers the debt, never below zero.
