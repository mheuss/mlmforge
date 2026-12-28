package platform

import "context"

// ConfigStore provides read-only access to system configuration.
// Each context reads its own config namespace. Config is loaded at startup
// from YAML/environment and is not mutated at runtime. Domain-specific
// business rules belong in the owning context's config, not here.
type ConfigStore interface {
	// Get retrieves a config value by key. Returns error if not found.
	Get(ctx context.Context, key string) (string, error)

	// GetWithDefault retrieves a config value, returning the default if not found.
	GetWithDefault(ctx context.Context, key string, defaultVal string) string

	// GetAll retrieves all config values matching a key prefix.
	GetAll(ctx context.Context, prefix string) (map[string]string, error)
}

// AuditWriter records structured audit events. Write-only append.
// Every context writes its own audit events through this interface.
// Operations reads the audit store for reporting via a separate query path.
type AuditWriter interface {
	// Write records a single audit event. Never fails silently.
	Write(ctx context.Context, event AuditEvent) error
}

// JobScheduler manages background job registration and execution.
// Contexts register jobs at startup. The scheduler calls handlers
// at the scheduled time. Jobs are the migration path for legacy
// cron bots (ADR, batch migration Phase 1).
type JobScheduler interface {
	// Register adds a job to the scheduler. Duplicate IDs are rejected.
	Register(ctx context.Context, job JobDefinition) error

	// Cancel removes a scheduled job.
	Cancel(ctx context.Context, jobID string) error
}

// SessionManager handles session lifecycle. Stubbed — full design
// deferred until Portals tier when AuthProvider is also designed.
type SessionManager interface {
	Create(ctx context.Context, userID string, zone string) (Session, error)
	Validate(ctx context.Context, sessionID string) (Session, error)
	Destroy(ctx context.Context, sessionID string) error
}

// EventStore persists and retrieves domain events. Append-only.
// Serves two purposes: event sourcing for the Network Engine (commission
// state rebuilt from event replay) and domain event persistence for all
// bounded contexts (cross-context communication via ADR-010).
//
// The default implementation uses PostgreSQL with JSONB payloads (ADR-005).
// Enterprise deployments can swap in EventStoreDB or Kafka without code
// changes — this interface is the abstraction boundary.
type EventStore interface {
	// Append writes one or more events to a stream atomically.
	// The expectedVersion parameter enforces optimistic concurrency:
	// if the stream's current version doesn't match, Append returns
	// a *ConcurrencyError.
	//
	// Use expectedVersion=0 to assert the stream is new.
	// Use expectedVersion=-1 to skip the version check (append unconditionally).
	//
	// When an event has a ClaimKey that another stream holds, Append returns a
	// *ClaimTakenError and stores nothing. The claim and the events commit
	// together or not at all. An expectedVersion that is already stale when
	// Append checks it is reported first.
	Append(ctx context.Context, stream string, expectedVersion int64, events []NewEvent) error

	// ReadStream returns events from a single stream, ordered by version,
	// starting at fromVersion (inclusive). Returns an empty slice if the
	// stream doesn't exist or has no events at or after fromVersion.
	// Pass limit=0 to read all matching events.
	ReadStream(ctx context.Context, stream string, fromVersion int64, limit int64) ([]Event, error)

	// ReadLastEvent returns the highest-versioned event in a stream, or nil when
	// the stream has no events.
	ReadLastEvent(ctx context.Context, stream string) (*Event, error)

	// ReadEvent returns the event with an ID, from any stream, or nil when no
	// event has that ID. An ID that is not a UUID is an error.
	ReadEvent(ctx context.Context, id string) (*Event, error)

	// ReadCategory returns events across all streams whose category matches
	// the given prefix. Category is the part of the stream name before the
	// first hyphen (e.g., category "order" matches streams "order-abc",
	// "order-def"). Returns events in global insertion order.
	//
	// Use afterPosition=0 to read from the beginning.
	// Pass limit=0 to read all matching events.
	ReadCategory(ctx context.Context, category string, afterPosition int64, limit int64) ([]Event, error)
}

// StreamReader reads the events of one stream at a time.
type StreamReader interface {
	// ReadStream returns events from a single stream, ordered by version,
	// starting at fromVersion (inclusive). Pass limit=0 to read all matching
	// events.
	ReadStream(ctx context.Context, stream string, fromVersion int64, limit int64) ([]Event, error)

	// ReadLastEvent returns the highest-versioned event in a stream, or nil when
	// the stream has no events.
	ReadLastEvent(ctx context.Context, stream string) (*Event, error)
}

// DeliverySource reads saved events by their global position.
type DeliverySource interface {
	// SafePosition returns a global position that no later append can land at
	// or below. It returns 0 for an empty store.
	SafePosition(ctx context.Context) (int64, error)

	// ReadRange returns events in any of categories, above position after and
	// at or below position upTo, in global insertion order. A stream's category
	// is the text before its first hyphen. With no categories it returns no events.
	// Pass limit=0 to read all matching events.
	ReadRange(ctx context.Context, categories []string, after, upTo, limit int64) ([]Event, error)
}
