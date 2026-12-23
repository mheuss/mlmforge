package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// checkStructureIDs fails when a structure has no canonical ID or shares one
// with another structure in the plan.
func checkStructureIDs(t *testing.T, where string, ids []string) {
	t.Helper()
	canonical := regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i, id := range ids {
		if !canonical.MatchString(id) || strings.Trim(id, "0-") == "" {
			t.Errorf("%s: structures[%d] has id %q", where, i, id)
		}
		if seen[id] {
			t.Errorf("%s: structures[%d] repeats id %q", where, i, id)
		}
		seen[id] = true
	}
}

func TestEveryAuthoredPlanFixtureGivesEachStructureItsOwnID(t *testing.T) {
	for _, dir := range []string{"valid", "invalid"} {
		paths, err := filepath.Glob(filepath.Join("testdata", dir, "*.yaml"))
		require.NoError(t, err)
		require.NotEmpty(t, paths, dir)
		for _, path := range paths {
			text, err := os.ReadFile(path)
			require.NoError(t, err)
			var plan struct {
				Structures []struct {
					ID string `yaml:"id"`
				} `yaml:"structures"`
			}
			require.NoError(t, yaml.Unmarshal(text, &plan), path)
			var ids []string
			for _, s := range plan.Structures {
				ids = append(ids, s.ID)
			}
			require.NotEmpty(t, ids, path)
			checkStructureIDs(t, path, ids)
		}
	}
}

type enginePlanIDs struct {
	Structures []struct {
		Config struct{ ID string }
	}
}

func (p enginePlanIDs) ids() []string {
	var ids []string
	for _, s := range p.Structures {
		ids = append(ids, s.Config.ID)
	}
	return ids
}

func TestEveryContractPlanFixtureGivesEachStructureItsOwnID(t *testing.T) {
	contracts, err := filepath.Glob(filepath.Join("..", "..", "engine", "testdata", "contracts", "*.json"))
	require.NoError(t, err)
	plans := 0
	for _, path := range contracts {
		text, err := os.ReadFile(path)
		require.NoError(t, err)
		var fixture struct {
			Setup      []json.RawMessage
			SetupRaw   []string `json:"setup_raw"`
			Request    json.RawMessage
			RequestRaw string `json:"request_raw"`
		}
		require.NoError(t, json.Unmarshal(text, &fixture), path)
		lines := []json.RawMessage{fixture.Request, json.RawMessage(fixture.RequestRaw)}
		lines = append(lines, fixture.Setup...)
		for _, raw := range fixture.SetupRaw {
			lines = append(lines, json.RawMessage(raw))
		}
		for _, line := range lines {
			var request struct {
				Op     string
				Params json.RawMessage
			}
			if json.Unmarshal(line, &request) != nil || request.Op != "load_plan" {
				continue
			}
			var plan enginePlanIDs
			require.NoError(t, json.Unmarshal(request.Params, &plan), path)
			require.NotEmpty(t, plan.ids(), path)
			checkStructureIDs(t, path, plan.ids())
			plans++
		}
	}
	require.NotZero(t, plans, "read no load_plan request from the contract fixtures")
}

func TestEveryGeneratedPlanFixtureGivesEachStructureItsOwnID(t *testing.T) {
	generated, err := filepath.Glob(filepath.Join("..", "..", "engine", "testdata", "config_contract", "fixtures", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, generated)
	for _, path := range generated {
		text, err := os.ReadFile(path)
		require.NoError(t, err)
		var plan enginePlanIDs
		require.NoError(t, json.Unmarshal(text, &plan), path)
		require.NotEmpty(t, plan.ids(), path)
		checkStructureIDs(t, path, plan.ids())
	}
}
