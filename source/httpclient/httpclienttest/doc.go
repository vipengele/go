// Package httpclienttest holds test doubles for code built on httpclient.
//
// A Transport replays a script of responses and errors in order, records every request it
// receives, and fails the test that created it when it is called more often than scripted or
// finished with steps unused.
package httpclienttest
