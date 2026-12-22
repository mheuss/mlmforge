package platform

// Use one of these as the first key of a two-key advisory lock. Changing a value
// stops old and new binaries excluding each other.
const (
	// TreeLockNamespace spells "tree" in ASCII.
	TreeLockNamespace int32 = 0x74726565
	// MigrateLockNamespace spells "migr" in ASCII.
	MigrateLockNamespace int32 = 0x6d696772
	// AppendLockNamespace spells "appd" in ASCII. Take it shared before inserting
	// into events, so that an exclusive holder knows no insert is open.
	AppendLockNamespace int32 = 0x61707064
)

// advisoryLockNamespaces lists the namespace constants above.
var advisoryLockNamespaces = []int32{TreeLockNamespace, MigrateLockNamespace, AppendLockNamespace}
