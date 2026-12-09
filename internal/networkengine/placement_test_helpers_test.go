package networkengine

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// requireRefusal fails unless err is a PolicyRefusal with code whose message contains every part.
func requireRefusal(t *testing.T, err error, code string, parts ...string) {
	t.Helper()
	var r *PolicyRefusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a PolicyRefusal %s", err, code)
	}
	if r.Code != code {
		t.Fatalf("code = %s, want %s (message: %s)", r.Code, code, r.Message)
	}
	for _, p := range parts {
		if !strings.Contains(r.Message, p) {
			t.Errorf("message %q does not contain %q", r.Message, p)
		}
	}
}

// requireSteps fails unless got equals want, step by step.
func requireSteps(t *testing.T, got []ChangeStep, err error, want *ChangeSet) {
	t.Helper()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !reflect.DeepEqual(got, want.Steps()) {
		t.Fatalf("steps:\n got  %s\n want %s", stepsText(got), stepsText(want.Steps()))
	}
}

// stepsText renders steps for a failure message.
func stepsText(steps []ChangeStep) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString("[" + s.Kind + " " + s.UserID)
		if s.ParentID != nil {
			b.WriteString(" parent=" + *s.ParentID)
		}
		if s.Position != nil {
			b.WriteString(" pos=" + positionText(s.Position))
		}
		if s.SponsorID != nil {
			b.WriteString(" sponsor=" + *s.SponsorID)
		}
		b.WriteString("] ")
	}
	return b.String()
}
