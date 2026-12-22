package platform

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// eventsInsert matches SQL that inserts into the events table, unqualified or
// in the public schema. It cannot see SQL assembled from parts, or a write that
// is not an INSERT, such as COPY.
var eventsInsert = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:[\\"]*public[\\"]*\s*\.\s*)?[\\"]*events\b`)

func TestEventsInsert_MatchesOnlyTheEventsTable(t *testing.T) {
	tests := []struct {
		sql  string
		want bool
	}{
		{`INSERT INTO events (id) VALUES ($1)`, true},
		{"insert  into\n\tEvents(id)", true},
		{`INSERT INTO "events" (id)`, true},
		{`"INSERT INTO \"events\" (id)"`, true},
		{`INSERT INTO public.events (id)`, true},
		{`INSERT INTO "public"."events" (id)`, true},
		{`INSERT INTO event_subscriptions (subscriber)`, false},
		{`INSERT INTO event_deliveries_parked (subscriber)`, false},
		{`INSERT INTO events_archive (id)`, false},
		{`SELECT id FROM events`, false},
	}
	for _, tc := range tests {
		t.Run(tc.sql, func(t *testing.T) {
			assert.Equal(t, tc.want, eventsInsert.MatchString(tc.sql))
		})
	}
}

// An insert into events must hold the shared append lock. Keeping every insert
// in one file keeps that easy to check.
func TestOnlyTheEventStoreInsertsIntoEvents(t *testing.T) {
	root := filepath.Dir(FindMigrationsDir(t))
	var inserts []string
	for _, dir := range []string{"cmd", "internal", "migrations"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			product := strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
			if !product && !strings.HasSuffix(path, ".sql") {
				return nil
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for range eventsInsert.FindAll(text, -1) {
				inserts = append(inserts, filepath.ToSlash(rel))
			}
			return nil
		})
		require.NoError(t, err)
	}

	assert.Equal(t, []string{"internal/platform/eventstore_postgres.go"}, inserts, "files holding an insert into events, once per insert")
}
