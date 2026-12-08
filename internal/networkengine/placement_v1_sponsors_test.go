package networkengine

import (
	"strings"
	"testing"
)

// chain is a unilevel line r <- a <- b <- c, each sponsored by its parent.
func chain(t *testing.T) TreeView {
	return testView(t, 0, nil,
		vrow("r", "", nil, 0, "", 1, "a"),
		vrow("a", "r", nil, 1, "r", 2, "b"),
		vrow("b", "a", nil, 2, "a", 3, "c"),
		vrow("c", "b", nil, 3, "b", 4))
}

func TestV1ChooseSponsor_ReturnsTheSponsorWhenItStays(t *testing.T) {
	got, err := v1Sponsors{}.ChooseSponsor(chain(t), nil, "c", map[string]bool{})
	if err != nil || got != "b" {
		t.Fatalf("got %q, %v; want b", got, err)
	}
}

func TestV1ChooseSponsor_ClimbsPastEveryLeavingSponsor(t *testing.T) {
	got, err := v1Sponsors{}.ChooseSponsor(chain(t), nil, "c", map[string]bool{"a": true, "b": true})
	if err != nil || got != "r" {
		t.Fatalf("got %q, %v; want r", got, err)
	}
}

func TestV1ChooseSponsor_RefusesWhenNoSponsorSurvives(t *testing.T) {
	_, err := v1Sponsors{}.ChooseSponsor(chain(t), nil, "c", map[string]bool{"r": true, "a": true, "b": true})
	requireRefusal(t, err, policyCodeSponsorlessWithRecruits, "recruit c", "[b a r]")
}

func TestV1ChooseSponsor_ErrorsOnARecruitTheViewLacks(t *testing.T) {
	_, err := v1Sponsors{}.ChooseSponsor(chain(t), nil, "zz", nil)
	if err == nil || !strings.Contains(err.Error(), "recruit zz is not in the view") {
		t.Fatalf("err = %v", err)
	}
}
