// Package roothook lets execctxtest reset the static root of execctx without execctx exporting a
// way to do it.
package roothook

// Reset returns the static root to unstarted. execctx sets it when it is initialised, so it is
// non-nil in every package that imports execctx. Only the caller whose Start succeeded may call it.
//
//nolint:gochecknoglobals // execctx hands execctxtest its unexported reset through this variable
var Reset func()
