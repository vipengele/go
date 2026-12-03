---
about: "spec.Default[T] infers T from its argument, so Default(5) on an Int64Flag or DurationFlag infers int: it compiles, Command.Validate reports the mistyped default and FlagOf.Get ignores it; a StringSlice flag copies every slice it takes or returns"
saw:
  - source/cli/spec/flag.go
  - source/cli/spec/command.go
---

- `Default` (`source/cli/spec/flag.go`) stores the option as `any`, and `newFlag` accepts it only when `cfg.def.(T)` holds. An untyped constant is an `int`, so `Default(5)` on `Int64Flag` or `DurationFlag` leaves `defaultErr` set, `Get` returns the zero value and `Command.Validate` reports it. The spelling is `Default(int64(5))` or `Default(30*time.Second)`.
- `FlagOf.Kind` switches on the type of `T`, so `time.Duration` and `int64` are told apart without `~` in the `FlagValue` union.
- `clone` in `flag.go` copies a `[]string` (nil when empty) on the way in (`newFlag`) and on the way out (`Get`, `Default`, `DefaultValue`), so nothing a caller holds aliases a flag's default and an unset slice flag is nil on every path. The cobra adapter's `read` stores nil for an empty slice so `Get(nil)` and `Get(inv)` agree.
