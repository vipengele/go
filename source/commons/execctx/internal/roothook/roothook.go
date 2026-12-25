// Package roothook lets execctxtest reset the static root of execctx without execctx exporting a
// way to do it.
package roothook

// Reset returns the static root to unstarted. execctx sets it when it is initialised, so it is
// non-nil in every package that imports execctx. execctxtest alone calls it, when a test
// completes: execctxtest.Start resets the root it started, and execctxtest.Reset whatever root the
// code under test started.
//
//nolint:gochecknoglobals // execctx hands execctxtest its unexported reset through this variable
var Reset func()
