package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewEmbeddedPipeline_ChecksPlansAsTheSchemaFileDoes(t *testing.T) {
	fromFile, err := NewPipeline(schemaPath(t))
	require.NoError(t, err)
	embedded, err := NewEmbeddedPipeline()
	require.NoError(t, err)
	for _, dir := range []string{"valid", "invalid"} {
		plans, err := filepath.Glob(filepath.Join("testdata", dir, "*.yaml"))
		require.NoError(t, err)
		require.NotEmpty(t, plans)
		for _, path := range plans {
			t.Run(dir+"/"+filepath.Base(path), func(t *testing.T) {
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				want, wantProblems, err := fromFile.Load(data)
				require.NoError(t, err)
				require.Equal(t, dir == "valid", want != nil)
				require.Equal(t, dir == "invalid", len(wantProblems) > 0)

				got, problems, err := embedded.Load(data)

				require.NoError(t, err)
				assert.Equal(t, want, got)
				assert.Equal(t, wantProblems, problems)
			})
		}
	}
}

func TestNewEmbeddedPipeline_WorksInADirectoryWhoseNameIsNoURL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a%zz")
	require.NoError(t, os.Mkdir(dir, 0o755))
	t.Chdir(dir)
	_, err := NewEmbeddedPipeline()
	require.NoError(t, err)
}
