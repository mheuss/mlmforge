package platform

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyTimeZonesSchema(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	columns := []string{"zone", "from_date", "recorded_at", "actor_type", "actor_id", "actor_verified", "permission", "request_id", "reason"}
	// row holds a value for each of columns.
	type row [9]any
	insert := func(r row) error {
		_, err := pool.Exec(t.Context(), `INSERT INTO company_time_zones
			(zone, from_date, recorded_at, actor_type, actor_id, actor_verified, permission, request_id, reason)
			VALUES ($1, $2::text::date, $3, $4, $5, $6, $7, $8, $9)`, r[:]...)
		return err
	}
	first := row{"UTC", nil, time.Now(), "admin", "a", false, "p", "r", "launch"}
	later := first
	later[1] = "2027-01-01"
	require.NoError(t, insert(first))
	require.NoError(t, insert(later))
	require.NoError(t, insert(later), "two changes for one date")
	refusal := func(r row) pgconn.PgError {
		var pgErr *pgconn.PgError
		if err := insert(r); !errors.As(err, &pgErr) {
			return pgconn.PgError{Message: fmt.Sprintf("not a Postgres error: %v", err)}
		}
		return *pgErr
	}

	assert.Equal(t, "company_time_zones_first_idx", refusal(first).ConstraintName, "a second row with no from_date")
	empty := map[string]string{
		"zone":       "company_time_zones_has_zone",
		"actor_type": "company_time_zones_has_actor",
		"actor_id":   "company_time_zones_has_actor",
		"permission": "company_time_zones_has_actor",
		"request_id": "company_time_zones_has_actor",
		"reason":     "company_time_zones_has_reason",
	}
	for i, column := range columns {
		r := later
		if constraint, ok := empty[column]; ok {
			r[i] = ""
			assert.Equal(t, constraint, refusal(r).ConstraintName, "an empty %s", column)
		}
		if column == "from_date" {
			continue
		}
		r[i] = nil
		got := refusal(r)
		assert.Equal(t, "23502", got.Code, "SQLSTATE for a null %s: %s", column, got.Message)
		assert.Equal(t, column, got.ColumnName, "the column refused for a null %s", column)
	}
}
