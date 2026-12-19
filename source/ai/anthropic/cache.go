package anthropic

import (
	"slices"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/ai/conversational"
)

// breakpoints are the positions of the cache breakpoints of a request, at most one in each of the three
// prefixes the provider caches in order: tools, system, messages. A position of -1 places none there. The
// provider allows four breakpoints; the adapter uses three.
//
// A breakpoint caches the prefix up to and including the block it sits on, so each goes on the last block
// marked cacheable: one placed earlier leaves cacheable blocks out of the cache, and one placed on an
// unmarked block makes every request that varies there write a new cache entry and never read one. A
// thinking block never carries one: Reasoning reports no mark, so the last cacheable content is always the
// last marked non-reasoning block. An empty or whitespace-only Text is dropped from the request and so is never cacheable: the
// breakpoint moves to the last marked block before it. Positions are those of the request's own slices.
//
// The provider caches the prefixes in wire order, so a breakpoint's prefix holds every earlier prefix whole.
// The system prompt carries one only when no tool is uncached, and the messages only when, in addition,
// every sent system block is marked; otherwise the breakpoint would cache content that changes between
// requests. The tool breakpoint has no earlier prefix and always sits on the last cacheable tool.
type breakpoints struct {
	tool    int
	system  int
	message int
	block   int
}

// placeBreakpoints returns the breakpoints of req. The tools are in the order of req.Tools.Specs, which
// puts every cacheable tool before the uncached ones, so the last cacheable tool ends the cached run.
func placeBreakpoints(req conversational.Request) breakpoints {
	specs := req.Tools.Specs()
	bp := breakpoints{
		tool:    lastIndex(specs, func(s conversational.ToolSpec) bool { return !s.Uncached }),
		system:  -1,
		message: -1,
		block:   -1,
	}
	if slices.ContainsFunc(specs, func(s conversational.ToolSpec) bool { return s.Uncached }) {
		return bp
	}
	bp.system = lastIndex(req.System, func(t conversational.Text) bool { return t.Cache && !blank(t.Text) })
	if slices.ContainsFunc(req.System, func(t conversational.Text) bool { return !t.Cache && !blank(t.Text) }) {
		return bp
	}
	for i := len(req.Messages) - 1; i >= 0 && bp.message < 0; i-- {
		if j := lastIndex(req.Messages[i].Content, cacheable); j >= 0 {
			bp.message, bp.block = i, j
		}
	}
	return bp
}

// cacheable reports whether c carries the cacheable mark and is sent. Reasoning has no mark, and an empty
// or whitespace-only Text is not sent.
func cacheable(c conversational.Content) bool {
	switch v := c.(type) {
	case conversational.Text:
		return v.Cache && !blank(v.Text)
	case conversational.ToolUse:
		return v.Cache
	case conversational.ToolResult:
		return v.Cache
	case conversational.Image:
		return v.Cache
	}
	return false
}

// lastIndex returns the index of the last item for which marked reports true, or -1.
func lastIndex[T any](items []T, marked func(T) bool) int {
	for i := len(items) - 1; i >= 0; i-- {
		if marked(items[i]) {
			return i
		}
	}
	return -1
}

// cacheControl returns a breakpoint carrying the model's cache TTL, which every breakpoint of a request
// shares.
func (s settings) cacheControl() sdk.CacheControlEphemeralParam {
	if s.cacheTTL == cacheTTL1h {
		return sdk.CacheControlEphemeralParam{TTL: sdk.CacheControlEphemeralTTLTTL1h}
	}
	return sdk.CacheControlEphemeralParam{TTL: sdk.CacheControlEphemeralTTLTTL5m}
}

// at returns cc when i is the breakpoint position want, and no breakpoint otherwise.
func at(i, want int, cc sdk.CacheControlEphemeralParam) sdk.CacheControlEphemeralParam {
	if i == want {
		return cc
	}
	return sdk.CacheControlEphemeralParam{}
}
