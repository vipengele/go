package conversational

import (
	"context"
	"iter"
)

// Model is a conversational model a provider adapter implements.
//
// Stream sends the request and yields the response as Events. A request that fails before any event, whether
// by Request.Validate, the network or the provider, yields exactly one (nil, err). An error after events ends
// the stream: the iterator yields (nil, err) and stops, and a provider's error event is surfaced the same
// way. Every error is an *ai.Error.
//
// A MessageStop is terminal and means success: an adapter emits it only once the response is known to have
// succeeded, and yields nothing after it, no error included.
//
// Leaving the range loop early cancels the stream: the adapter stops reading and releases the connection
// before the loop statement returns.
type Model interface {
	Stream(ctx context.Context, req Request) iter.Seq2[Event, error]
}

// Complete sends the request and returns the whole response; it is Collect of m.Stream. On a failure after
// events it returns the response assembled so far with the error, as Collect does.
func Complete(ctx context.Context, m Model, req Request) (*Response, error) {
	return Collect(m.Stream(ctx, req))
}

// Collect folds a stream into a Response with an Accumulator and stops reading at the first error.
//
// Collect stops pulling the stream at the MessageStop, so an adapter that waits for the transport to close
// after it cannot hold back a complete response.
//
// When the stream fails after its MessageStart, or ends before its MessageStop, Collect returns the
// Response assembled from the completed blocks together with the error, and a block still open is left out.
// When the stream fails before any event, the Response is nil. A stream that ends with no MessageStop is an
// *ai.Error of kind ai.Other.
func Collect(seq iter.Seq2[Event, error]) (*Response, error) {
	var acc Accumulator
	var err error
	for ev, e := range seq {
		if e != nil {
			err = e
			break
		}
		if err = acc.Add(ev); err != nil {
			break
		}
		if acc.done {
			break
		}
	}
	if err == nil && !acc.done {
		err = protocolError("stream ended before the message stop")
	}
	if !acc.started {
		return nil, err
	}
	return acc.Response(), err
}
