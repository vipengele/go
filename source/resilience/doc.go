// Package resilience holds the resilience policies of the vipengele platform: a timeout, and the
// retry, circuit breaker, rate limiter and bulkhead, each wrapping a call and sharing one
// contract so that policies compose in any order. Time comes from the commons clock, so a test
// drives a policy with manual time and never sleeps.
package resilience
