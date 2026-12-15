package memstore_test

import (
	"testing"

	"go.vipengele.org/jobs/core"
	"go.vipengele.org/jobs/core/memstore"
	"go.vipengele.org/jobs/core/storetest"
)

func TestStore(t *testing.T) {
	s := memstore.New()
	storetest.Run(t, func(*testing.T) core.Store {
		s.Reset()
		return s
	})
}
