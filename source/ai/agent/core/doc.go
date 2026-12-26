// Package agent is the core of an agent: a conversational model, its tools and a [Store] that
// keeps the conversation between turns. The Store is the Agent's only persistence contract: a
// caller supplies an implementation, and the Agent reads the conversation from it before a turn
// and writes the turn's messages back after it. The model and its tools are those of
// [go.vipengele.org/ai/conversational/core], and the messages those of [go.vipengele.org/ai/core].
package agent
