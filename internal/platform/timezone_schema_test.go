package platform

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyTimeZonesSchema(t *testing.T) {
	if pgContainer == nil {
		t.Skip("Postgres container not available")
	}
	pool := pgContainer.NewPool(t)
	// row holds a zone, a date, an actor type, ID, permission and request ID, and a reason.
	type row [7]any
	insert := func(r row) error {
		_, err := pool.Exec(t.Context(), `INSERT INTO company_time_zones
			(zone, from_date, recorded_at, actor_type, actor_id, actor_verified, permission, request_id, reason)
			VALUES ($1, $2::text::date, now(), $3, $4, false, $5, $6, $7)`, r[:]...)
		return err
	}
	first := row{"UTC", nil, "admin", "a", "p", "r", "launch"}
	later := row{"UTC", "2027-01-01", "admin", "a", "p", "r", "launch"}
	require.NoError(t, insert(first))
	require.NoError(t, insert(later))
	require.NoError(t, insert(later), "two changes for one date")
	refused := func(r row, constraint string) {
		t.Helper()
		var pgErr *pgconn.PgError
		require.ErrorAs(t, insert(r), &pgErr)
		assert.Equal(t, constraint, pgErr.ConstraintName)
	}

	refused(first, "company_time_zones_first_idx")
	for column, constraint := range map[int]string{0: "company_time_zones_has_zone", 2: "company_time_zones_has_actor", 3: "company_time_zones_has_actor",
		4: "company_time_zones_has_actor", 5: "company_time_zones_has_actor", 6: "company_time_zones_has_reason"} {
		r := later
		r[column] = ""
		refused(r, constraint)
	}
}
