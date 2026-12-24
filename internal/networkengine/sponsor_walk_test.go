package networkengine

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNearestSurvivor(t *testing.T) {
	sponsors := map[string]string{"d": "c", "c": "b", "b": "a", "a": "", "x": "y", "y": "x"}
	for name, tc := range map[string]struct {
		from, first string
		leaving     map[string]bool
		want        string
		walked      []string
		err         string
	}{
		"the first sponsor stays":        {"d", "c", nil, "c", nil, ""},
		"it climbs past leaving ones":    {"d", "c", map[string]bool{"c": true, "b": true}, "a", []string{"c", "b"}, ""},
		"nobody survives":                {"d", "c", map[string]bool{"c": true, "b": true, "a": true}, "", []string{"c", "b", "a"}, ""},
		"there is no sponsor to start":   {"a", "", nil, "", nil, ""},
		"the chain loops back to from":   {"x", "y", map[string]bool{"y": true}, "", []string{"y"}, "the sponsor chain from x reaches x twice"},
		"the leaving sponsors loop":      {"d", "x", map[string]bool{"x": true, "y": true}, "", []string{"x", "y"}, "the sponsor chain from d reaches x twice"},
		"a leaving sponsor is not found": {"d", "z", map[string]bool{"z": true}, "", []string{"z"}, "sponsor z on the chain from d is not in the view"},
	} {
		t.Run(name, func(t *testing.T) {
			got, walked, err := nearestSurvivor(tc.from, tc.first, tc.leaving, func(id string) (string, bool) {
				sponsor, ok := sponsors[id]
				return sponsor, ok
			})

			require.Equal(t, tc.want, got)
			require.Equal(t, tc.walked, walked)
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.err)
		})
	}
}
