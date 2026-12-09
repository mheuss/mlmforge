package networkengine

import (
	"context"
	"reflect"
	"testing"
)

func (c *ChangeSet) apply(t *testing.T, client *EngineClient, structure string) ApplyChangeResult {
	t.Helper()
	r, err := client.ApplyChange(context.Background(), structure, c.Steps(), "test-event")
	if err != nil {
		t.Fatalf("apply_change: %v", err)
	}
	return r
}

func TestChangeSetBuilder_EmitsEveryStepKind(t *testing.T) {
	steps := NewChangeSet().
		Root("r", 1).
		Place("p", "r", intPtr(1), "r", 2).
		Move("p", "q", intPtr(0)).
		DetachLeaf("a").
		DetachNode("b").
		DetachSubtree("c", true).
		SetSponsor("d", "e").
		Steps()

	kinds := []string{StepPlaceRoot, StepPlace, StepMove, StepDetachLeaf, StepDetachNode, StepDetachSubtree, StepSetSponsor}
	if len(steps) != len(kinds) {
		t.Fatalf("got %d steps, want %d", len(steps), len(kinds))
	}
	for i, k := range kinds {
		if steps[i].Kind != k {
			t.Errorf("step %d kind = %q, want %q", i, steps[i].Kind, k)
		}
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	num := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	if s := steps[0]; s.UserID != "r" || s.EnrolledAt == nil || *s.EnrolledAt != 1 || s.ParentID != nil || s.SponsorID != nil {
		t.Errorf("root = %+v", s)
	}
	if s := steps[1]; s.UserID != "p" || str(s.ParentID) != "r" || num(s.Position) != 1 || str(s.SponsorID) != "r" || s.EnrolledAt == nil || *s.EnrolledAt != 2 {
		t.Errorf("place = %+v", s)
	}
	if s := steps[2]; s.UserID != "p" || str(s.ParentID) != "q" || num(s.Position) != 0 || s.SponsorID != nil {
		t.Errorf("move = %+v", s)
	}
	if s := steps[3]; s.UserID != "a" || s.ParentID != nil {
		t.Errorf("detach_leaf = %+v", s)
	}
	if s := steps[4]; s.UserID != "b" || s.ParentID != nil {
		t.Errorf("detach_node = %+v", s)
	}
	if s := steps[5]; s.UserID != "c" || s.ToTank == nil || !*s.ToTank {
		t.Errorf("detach_subtree = %+v", s)
	}
	if s := steps[6]; s.UserID != "d" || str(s.SponsorID) != "e" || s.ParentID != nil {
		t.Errorf("set_sponsor = %+v", s)
	}
}

func TestChangeSetBuilder_CopiesThePosition(t *testing.T) {
	add := map[string]func(cs *ChangeSet, user string, pos *int){
		"place": func(cs *ChangeSet, user string, pos *int) { cs.Place(user, "p", pos, "p", 0) },
		"move":  func(cs *ChangeSet, user string, pos *int) { cs.Move(user, "p", pos) },
	}
	for name, step := range add {
		t.Run(name, func(t *testing.T) {
			pos := 1
			cs := NewChangeSet()
			step(cs, "a", &pos)
			pos = 2
			step(cs, "b", &pos)

			steps := cs.Steps()
			if len(steps) != 2 || steps[0].Position == nil || steps[1].Position == nil {
				t.Fatalf("steps = %+v; want two steps, each with a position", steps)
			}
			if *steps[0].Position != 1 || *steps[1].Position != 2 {
				t.Fatalf("positions = %d, %d; want 1, 2", *steps[0].Position, *steps[1].Position)
			}
		})
	}
}

func TestChangeSetBuilder_StepsIsACopy(t *testing.T) {
	cs := NewChangeSet().DetachLeaf("a")
	got := cs.Steps()
	if len(got) != 1 {
		t.Fatalf("steps = %+v; want one step", got)
	}
	got[0].UserID = "changed"

	if cs.Steps()[0].UserID != "a" {
		t.Fatalf("builder step = %q after editing the returned slice; want \"a\"", cs.Steps()[0].UserID)
	}
}

func TestChangeSetBuilder_StepsCopiesEveryPointerField(t *testing.T) {
	var step, want ChangeStep
	sv, wv := reflect.ValueOf(&step).Elem(), reflect.ValueOf(&want).Elem()
	var pointers []string
	for i := range sv.NumField() {
		f := sv.Field(i)
		switch f.Kind() {
		case reflect.String:
		case reflect.Pointer:
			f.Set(reflect.New(f.Type().Elem()))
			wv.Field(i).Set(reflect.New(f.Type().Elem()))
			pointers = append(pointers, sv.Type().Field(i).Name)
		default:
			t.Fatalf("ChangeStep field %s is a %s; decide how Steps copies it, then add a case here", sv.Type().Field(i).Name, f.Kind())
		}
	}
	if len(pointers) == 0 {
		t.Fatal("ChangeStep has no pointer fields; this test checks nothing")
	}
	cs := &ChangeSet{steps: []ChangeStep{step}}

	got := cs.Steps()
	gv := reflect.ValueOf(&got[0]).Elem()
	for _, name := range pointers {
		elem := gv.FieldByName(name).Elem()
		switch elem.Kind() {
		case reflect.String:
			elem.SetString("changed")
		case reflect.Int, reflect.Int64:
			elem.SetInt(99)
		case reflect.Bool:
			elem.SetBool(true)
		default:
			t.Fatalf("field %s points to a %s; add a case that changes it", name, elem.Kind())
		}
	}

	after := cs.Steps()
	for _, name := range pointers {
		a, w := reflect.ValueOf(after[0]).FieldByName(name).Elem(), wv.FieldByName(name).Elem()
		if !reflect.DeepEqual(a.Interface(), w.Interface()) {
			t.Errorf("%s = %v after a write through an earlier copy, want %v", name, a.Interface(), w.Interface())
		}
	}
}
