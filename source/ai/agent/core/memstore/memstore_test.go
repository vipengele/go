package memstore_test

import (
	"testing"

	agent "go.vipengele.org/ai/agent/core"
	"go.vipengele.org/ai/agent/core/memstore"
	"go.vipengele.org/ai/agent/core/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, func(_ *testing.T, c agent.Clock) agent.Store { return memstore.New(c) })
}
