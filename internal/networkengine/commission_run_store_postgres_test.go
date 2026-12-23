package networkengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/dec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The copy source is the bypass path named by docs/development/config-types.md:
// bytes reach the money table through Values, and SaveResults' own validation
// is not on that path if a future caller builds the source directly. These
// exercise it head-on, since going through SaveResults never reaches these
// branches.
func TestCommissionResultCopySourceRejectsBadRows(t *testing.T) {
	cases := []struct {
		name string
		in   CommissionResultInput
	}{
		// The one field with no CHECK behind it. Everything else here would
		// also be caught by the database; a nil earner would not.
		{"nil earner id", CommissionResultInput{EarnerID: uuid.Nil, DollarAmount: dec.MustParse("1"), Detail: json.RawMessage(`{"v":1}`)}},
		// Must not become {}. detail is NOT NULL with a jsonb_typeof CHECK,
		// and defaulting would persist a caller bug as if it were deliberate.
		{"nil detail", CommissionResultInput{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: nil}},
		{"empty detail", CommissionResultInput{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: json.RawMessage{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := newCommissionResultCopySource(uuid.New(), "primary", []CommissionResultInput{tc.in})
			if !src.Next() {
				t.Fatal("Next should yield the one row")
			}
			if _, err := src.Values(); err == nil {
				t.Fatal("expected Values to reject the row")
			}
		})
	}
}

// The amount crosses as a decimal string, not as a float, so NUMERIC stores
// exactly what Go had rather than whatever textual form the driver picks.
func TestCommissionResultCopySourceFormatsAmounts(t *testing.T) {
	cases := []struct {
		amount string
		want   string
	}{
		{"10.5", "10.5"},
		{"-12.34", "-12.34"},
		{"0", "0"},
		{"0.1", "0.1"},
		{"1e-7", "0.0000001"},
		{"1234567890.123456", "1234567890.123456"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			src := newCommissionResultCopySource(uuid.New(), "primary", []CommissionResultInput{
				{EarnerID: uuid.New(), DollarAmount: dec.MustParse(tc.amount), Detail: json.RawMessage(`{"v":1}`)},
			})
			if !src.Next() {
				t.Fatal("Next should yield the one row")
			}
			vals, err := src.Values()
			if err != nil {
				t.Fatalf("Values: %v", err)
			}
			if got := vals[3]; got != tc.want {
				t.Fatalf("dollar_amount = %v, want %q", got, tc.want)
			}
		})
	}
}

// Next must report exhaustion rather than running past the slice, since
// CopyFrom drives it until it returns false.
func TestCommissionResultCopySourceStopsAtTheEnd(t *testing.T) {
	src := newCommissionResultCopySource(uuid.New(), "primary", []CommissionResultInput{
		{EarnerID: uuid.New(), DollarAmount: dec.MustParse("1"), Detail: json.RawMessage(`{"v":1}`)},
	})
	if !src.Next() {
		t.Fatal("first Next should yield the row")
	}
	if src.Next() {
		t.Fatal("second Next should report exhaustion")
	}
	if err := src.Err(); err != nil {
		t.Fatalf("Err = %v, want nil", err)
	}
}

// An empty batch yields nothing at all — SaveResults skips CopyFrom entirely
// in that case, which is what makes "clear this structure" work.
func TestCommissionResultCopySourceHandlesAnEmptyBatch(t *testing.T) {
	src := newCommissionResultCopySource(uuid.New(), "primary", nil)
	if src.Next() {
		t.Fatal("an empty batch should yield no rows")
	}
}

func TestPostgresCommissionRunStore(t *testing.T) {
	if pgContainer == nil {
		t.Skip("postgres container unavailable")
	}
	runCommissionRunStoreSuite(t, func(t *testing.T) CommissionRunStore {
		return NewPostgresCommissionRunStore(pgContainer.NewPool(t))
	})
}

func TestScanCommissionResultsRefusesNonFiniteText(t *testing.T) {
	if pgContainer == nil {
		t.Skip("postgres container unavailable")
	}
	pool := pgContainer.NewPool(t)
	ctx := context.Background()
	for _, text := range []string{"NaN", "Infinity", "-Infinity"} {
		rows, err := pool.Query(ctx, `SELECT 1::bigint, $1::uuid, 'primary'::text, $2::uuid, $3::numeric::text, '{"v":1}'::jsonb`, uuid.New(), uuid.New(), text)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		_, err = scanCommissionResults(rows)
		rows.Close()
		if err == nil || !strings.Contains(err.Error(), `dollar_amount "`+text+`"`) {
			t.Fatalf("dollar_amount %q: want a refusal naming the text, got %v", text, err)
		}
	}
}

// runInsertCounter is a pgx tracer that counts the CreateRun inserts sent.
type runInsertCounter struct{ sent int }

func (c *runInsertCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == insertRunSQL {
		c.sent++
	}
	return ctx
}

func (*runInsertCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresCreateRun_APeriodIDTooLongForAnIndexIsRefusedAfterOneAttempt(t *testing.T) {
	if pgContainer == nil {
		t.Skip("postgres container unavailable")
	}
	inserts := &runInsertCounter{}
	cfg := pgContainer.NewPool(t).Config()
	cfg.ConnConfig.Tracer = inserts
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	// Random, because Postgres compresses a repetitive value to fit the index.
	raw := make([]byte, 2250)
	_, err = rand.NewChaCha8([32]byte{}).Read(raw)
	require.NoError(t, err)

	_, err = NewPostgresCommissionRunStore(pool).CreateRun(context.Background(), base64.RawStdEncoding.EncodeToString(raw), validHash)

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "54000", pgErr.Code, "SQLSTATE of the refusal")
	assert.Equal(t, 1, inserts.sent, "inserts sent")
}

func TestIsActiveRunConflict_NeedsTheCodeAndTheIndexName(t *testing.T) {
	cases := map[string]struct {
		code, constraint string
		want             bool
	}{
		"a duplicate active period":                {"23505", "commission_runs_active_period_idx", true},
		"a value too large for the active index":   {"54000", "commission_runs_active_period_idx", false},
		"a value too large for the id-period key":  {"54000", "commission_runs_id_period_id_key", false},
		"a duplicate of another key on this table": {"23505", "commission_runs_id_period_id_key", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := fmt.Errorf("insert: %w", &pgconn.PgError{Code: tc.code, ConstraintName: tc.constraint})

			assert.Equal(t, tc.want, isActiveRunConflict(err))
		})
	}
}
