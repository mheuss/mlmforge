package networkengine

import (
	"reflect"
	"testing"
)

func TestV1TankOrder_SortsPlacedAndNeverPlacedByAddedVersion(t *testing.T) {
	placedEarly := TankEntry{UserID: "p2", FirstPlacedVersion: int64Ptr(2), EnteredVersion: 9}
	neverPlaced := TankEntry{UserID: "n3", EnteredVersion: 3}
	placedLate := TankEntry{UserID: "p5", FirstPlacedVersion: int64Ptr(5), EnteredVersion: 8}
	in := []TankEntry{placedLate, neverPlaced, placedEarly}

	got := SortTank(in, v1TankOrder)

	want := []TankEntry{placedEarly, neverPlaced, placedLate}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %+v, want %+v", got, want)
	}
	if in[0].UserID != "p5" {
		t.Errorf("input after SortTank = %+v, want p5 first", in)
	}
}

func TestV1TankOrder_BreaksATieOnOneEventByUserID(t *testing.T) {
	b := TankEntry{UserID: "b", EnteredVersion: 7}
	a := TankEntry{UserID: "a", EnteredVersion: 7}
	got := SortTank([]TankEntry{b, a}, v1TankOrder)
	if got[0].UserID != "a" || got[1].UserID != "b" {
		t.Fatalf("order = %+v, want a then b", got)
	}
}
