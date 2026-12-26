package platform

// Use one of these as the first key of a two-key advisory lock. Changing a value
// stops old and new binaries excluding each other.
const (
	// TreeLockNamespace spells "tree" in ASCII.
	TreeLockNamespace int32 = 0x74726565
	// MigrateLockNamespace spells "migr" in ASCII.
	MigrateLockNamespace int32 = 0x6d696772
	// AppendLockNamespace spells "appd" in ASCII.
	AppendLockNamespace int32 = 0x61707064
	// DeliveryLockNamespace spells "dlvr" in ASCII.
	DeliveryLockNamespace int32 = 0x646c7672
	// CommissionPeriodLockNamespace spells "comm" in ASCII.
	CommissionPeriodLockNamespace int32 = 0x636f6d6d
	// RankPeriodLockNamespace spells "rank" in ASCII.
	RankPeriodLockNamespace int32 = 0x72616e6b
)

// advisoryLockNamespaces lists the namespace constants above.
var advisoryLockNamespaces = []int32{TreeLockNamespace, MigrateLockNamespace, AppendLockNamespace, DeliveryLockNamespace,
	CommissionPeriodLockNamespace, RankPeriodLockNamespace}
