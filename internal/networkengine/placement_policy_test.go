package networkengine

import "testing"

func TestPolicyRefusal_ErrorNamesTheCodeAndTheMessage(t *testing.T) {
	err := &PolicyRefusal{Code: policyCodeRemovalDownlineDoesNotFit, Message: "user a has 2 children"}
	if got, want := err.Error(), "placement policy refused [REMOVAL_DOWNLINE_DOES_NOT_FIT]: user a has 2 children"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestPositionText_RendersNullAndNumbers(t *testing.T) {
	if got := positionText(nil); got != "null" {
		t.Errorf("positionText(nil) = %q, want null", got)
	}
	if got := positionText(intPtr(3)); got != "3" {
		t.Errorf("positionText(3) = %q, want 3", got)
	}
}
