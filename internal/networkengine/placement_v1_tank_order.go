package networkengine

import "slices"

// addedVersion is the version a tank entry was added to the structure (MLM-1247).
func addedVersion(e TankEntry) int64 {
	if e.FirstPlacedVersion != nil {
		return *e.FirstPlacedVersion
	}
	return e.EnteredVersion
}

// v1TankOrder lists the tank by added version, then user ID.
func v1TankOrder(a, b TankEntry) bool {
	if av, bv := addedVersion(a), addedVersion(b); av != bv {
		return av < bv
	}
	return a.UserID < b.UserID
}

// SortTank returns a copy of entries in order's listing order.
func SortTank(entries []TankEntry, order TankOrder) []TankEntry {
	out := slices.Clone(entries)
	slices.SortStableFunc(out, func(a, b TankEntry) int {
		switch {
		case order(a, b):
			return -1
		case order(b, a):
			return 1
		}
		return 0
	})
	return out
}
