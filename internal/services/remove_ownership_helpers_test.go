package services

import (
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// genLabel is the label a deploy marks its containers with.
const genLabel = runtime.LabelGeneration

// saveProxiedRecord records proxied copy id of slug beside the row of
// generation gen, as DeployProxied does.
func saveProxiedRecord(t *testing.T, st *store.Store, id int64, slug, gen string) {
	t.Helper()
	if err := st.SaveProxiedCopyAt(id, slug, nil, gen); err != nil {
		t.Error(err)
	}
}

// withoutRevisionRecheck turns off a removal's revision reads before each
// step, so only the label rule and the final transaction are left.
func withoutRevisionRecheck(t *testing.T) {
	t.Helper()
	recheckRevision = false
	t.Cleanup(func() { recheckRevision = true })
}
