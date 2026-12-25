package networkengine

import "testing"

func TestMemoryStructureLinkStore(t *testing.T) {
	runStructureLinkStoreSuite(t, func(*testing.T) StructureLinkStore { return NewMemoryStructureLinkStore() })
}
