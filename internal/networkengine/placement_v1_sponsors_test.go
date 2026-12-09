package networkengine

import (
	"strings"
	"testing"
)

// chain is a unilevel line r <- a <- b <- c, each sponsored by its parent.
func chain(t *testing.T) TreeView {
	t.Helper()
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

func TestV1ChooseSponsor_Errors(t *testing.T) {
	cycle := testView(t, 0, nil,
		vrow("x", "", nil, 0, "", 1),
		vrow("p", "x", nil, 1, "q", 2, "q", "r"),
		vrow("q", "p", nil, 2, "p", 3, "p"),
		vrow("r", "q", nil, 3, "p", 4))
	cases := []struct {
		name    string
		v       TreeView
		recruit string
		leaving map[string]bool
		want    string
	}{
		{"a cycle among leaving sponsors", cycle, "r", map[string]bool{"p": true, "q": true}, "the sponsor chain from r reaches p twice"},
		{"a cycle back to the recruit", cycle, "q", map[string]bool{"p": true}, "the sponsor chain from q reaches q twice"},
		{"a leaving sponsor the view lacks", testView(t, 0, nil,
			vrow("x", "", nil, 0, "", 1),
			vrow("y", "x", nil, 1, "zz", 2)), "y", map[string]bool{"zz": true}, "sponsor zz on the chain from y is not in the view"},
		{"a recruit with no sponsor", chain(t), "r", map[string]bool{}, "recruit r has no sponsor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := v1Sponsors{}.ChooseSponsor(tc.v, nil, tc.recruit, tc.leaving)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
