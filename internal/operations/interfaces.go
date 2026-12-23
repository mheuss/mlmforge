package operations

import "context"

// TicketManager handles customer service ticket lifecycle.
// Tickets can reference any entity in the system via generic
// related entities — orders, commissions, autoships, chargebacks,
// tree placements, products, etc.
type TicketManager interface {
	Create(ctx context.Context, req TicketRequest) (Ticket, error)
	GetByID(ctx context.Context, ticketID string) (Ticket, error)
	List(ctx context.Context, filter TicketFilter) (TicketPage, error)
	AddResponse(ctx context.Context, ticketID string, resp TicketResponse) error
	UpdateStatus(ctx context.Context, ticketID string, newStatus string) error
	Assign(ctx context.Context, ticketID string, adminUserID string) error
}

// CaseManager tracks people who are waiting for a place in a tree. A person
// has at most one open case per tree. A notice opens and closes a case, and an
// admin can withdraw one that a refused placement opened.
type CaseManager interface {
	// Handle records what n says. A notice handled before changes nothing.
	Handle(ctx context.Context, n CaseNotice) error

	// ListOpen returns the open cases that match filter, oldest first.
	ListOpen(ctx context.Context, filter CaseFilter) ([]Case, error)

	// Get returns one case and its history in the order it was recorded.
	// The error wraps ErrCaseNotFound when no case has the ID.
	Get(ctx context.Context, caseID string) (Case, []CaseEntry, error)

	// Withdraw closes a refused_placement case and returns it. The error wraps
	// a *CaseNotWithdrawableError when the case is a tank case or is closed.
	Withdraw(ctx context.Context, caseID string, by CaseActor, reason string) (Case, error)
}

// ReportRunner provides cross-cutting reporting (ADR-011).
// Operations owns reports spanning 2+ contexts. Single-context
// reports live with their owning context. Generic runner pattern —
// reports are data-driven, not code-driven per report type.
type ReportRunner interface {
	// ListReports returns available report definitions.
	ListReports(ctx context.Context) ([]ReportDefinition, error)

	// RunReport executes a report with the given parameters, paginated.
	RunReport(ctx context.Context, req ReportRequest) (ReportResult, error)

	// ExportReport generates a downloadable file in the requested format.
	ExportReport(ctx context.Context, req ReportRequest, format ExportFormat) ([]byte, error)
}

// ContentManager provides simple CMS for admin-managed back office
// pages (announcements, policy documents, training materials).
// Status-based versioning: published, draft, archived.
type ContentManager interface {
	GetContent(ctx context.Context, contentID string) (Content, error)
	GetBySlug(ctx context.Context, slug string) (Content, error)
	List(ctx context.Context, filter ContentFilter) (ContentPage, error)
}
