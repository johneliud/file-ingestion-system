package summaries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound reports that the requesting user has no stored summary for the requested document.
	ErrNotFound = errors.New("document summary not found")

	// ErrDocumentNotFound reports that no document with the requested id belongs to the requesting user.
	ErrDocumentNotFound = errors.New("document not found")
)

// maxProviderLength and maxModelLength mirror the VARCHAR widths of provider and model, and maxEntriesPerField is the per-array limit.
const (
	maxProviderLength  = 64
	maxModelLength     = 128
	maxEntriesPerField = 100

	// StatusCompleted is the only status a summary row holds for a validated result, because a failed regeneration never overwrites a stored summary.
	StatusCompleted = "completed"
)

// StructuredSummary is the validated summary payload stored as JSONB, with every field present.
type StructuredSummary struct {
	Overview          string   `json:"overview"`
	KeyPoints         []string `json:"key_points"`
	ImportantFindings []string `json:"important_findings"`
	Conclusions       []string `json:"conclusions"`
	NotableDetails    []string `json:"notable_details"`
}

// Summary is one stored document_summaries row, the current summary of a document.
type Summary struct {
	DocumentID           uuid.UUID
	Summary              StructuredSummary
	Provider             string
	Model                string
	InputTokens          *int32
	OutputTokens         *int32
	TotalTokens          *int32
	GenerationDurationMs int64
	Status               string
	ErrorMessage         *string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// SaveParams carries a completed summarization result for one document, before validation and normalization.
type SaveParams struct {
	Summary              StructuredSummary
	Provider             string
	Model                string
	InputTokens          *int32
	OutputTokens         *int32
	TotalTokens          *int32
	GenerationDurationMs int64
	Status               string
}

// Repository reads and writes document summaries, and every statement it issues binds its values as parameters.
type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository builds a repository over an established connection pool.
func NewRepository(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("create document summary repository: database pool is required")
	}

	return &Repository{pool: pool}, nil
}

// Save stores a completed summary for a document, replacing the current row in one upsert so a save is never partial.
func (r *Repository) Save(ctx context.Context, userID, documentID uuid.UUID, params SaveParams) error {
	// The guards and the validation answer before the transaction opens, so a rejected call never reaches a nil or unreachable pool.
	validated, summaryJSON, err := prepareSave(userID, documentID, params)
	if err != nil {
		return err
	}

	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return r.saveSummary(ctx, tx, userID, documentID, validated, summaryJSON)
	})
}

// SaveInTx stores a completed summary inside the caller's transaction, so a worker that completes a document commits its summary together with the rest of that completion.
func (r *Repository) SaveInTx(ctx context.Context, tx pgx.Tx, userID, documentID uuid.UUID, params SaveParams) error {
	validated, summaryJSON, err := prepareSave(userID, documentID, params)
	if err != nil {
		return err
	}

	return r.saveSummary(ctx, tx, userID, documentID, validated, summaryJSON)
}

// prepareSave validates one save and encodes its normalized summary, so both entry points refuse a bad result before any statement runs.
func prepareSave(userID, documentID uuid.UUID, params SaveParams) (SaveParams, []byte, error) {
	if userID == uuid.Nil {
		return SaveParams{}, nil, errors.New("save summary: user id is required")
	}
	if documentID == uuid.Nil {
		return SaveParams{}, nil, fmt.Errorf("save summary for document %s for user %s: %w", documentID, userID, ErrDocumentNotFound)
	}

	validated, err := validateSaveParams(params)
	if err != nil {
		return SaveParams{}, nil, fmt.Errorf("save summary for document %s: %w", documentID, err)
	}

	// Marshaling the normalized summary keeps every array present, because a nil slice would encode as JSON null.
	summaryJSON, err := json.Marshal(validated.Summary)
	if err != nil {
		return SaveParams{}, nil, fmt.Errorf("encode summary of document %s: %w", documentID, err)
	}

	return validated, summaryJSON, nil
}

// saveSummary writes one validated summary inside the caller's transaction.
func (r *Repository) saveSummary(
	ctx context.Context,
	tx pgx.Tx,
	userID, documentID uuid.UUID,
	validated SaveParams,
	summaryJSON []byte,
) error {
	// Ownership is confirmed before the upsert, so a save for another user's document never overwrites its summary.
	const ownerQuery = `SELECT 1 FROM documents WHERE id = $1 AND user_id = $2`
	var owned int
	if err := tx.QueryRow(ctx, ownerQuery, documentID, userID).Scan(&owned); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("save summary for document %s for user %s: %w", documentID, userID, ErrDocumentNotFound)
		}
		return fmt.Errorf("read the owner of document %s: %w", documentID, err)
	}

	const upsertQuery = `INSERT INTO document_summaries (
			document_id, summary_jsonb, provider, model, input_tokens, output_tokens, total_tokens,
			generation_duration_ms, status, error_message
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULL)
		ON CONFLICT (document_id) DO UPDATE SET
			summary_jsonb = EXCLUDED.summary_jsonb,
			provider = EXCLUDED.provider,
			model = EXCLUDED.model,
			input_tokens = EXCLUDED.input_tokens,
			output_tokens = EXCLUDED.output_tokens,
			total_tokens = EXCLUDED.total_tokens,
			generation_duration_ms = EXCLUDED.generation_duration_ms,
			status = EXCLUDED.status,
			error_message = NULL,
			updated_at = now()`

	if _, err := tx.Exec(ctx, upsertQuery,
		documentID, summaryJSON, validated.Provider, validated.Model,
		validated.InputTokens, validated.OutputTokens, validated.TotalTokens,
		validated.GenerationDurationMs, validated.Status,
	); err != nil {
		return fmt.Errorf("save summary for document %s: %w", documentID, err)
	}

	return nil
}

// Read returns the current summary of a document, and ErrNotFound when the user has no stored summary for it.
func (r *Repository) Read(ctx context.Context, userID, documentID uuid.UUID) (*Summary, error) {
	if userID == uuid.Nil || documentID == uuid.Nil {
		return nil, fmt.Errorf("read summary of document %s for user %s: %w", documentID, userID, ErrNotFound)
	}

	const query = `SELECT s.document_id, s.summary_jsonb, s.provider, s.model, s.input_tokens, s.output_tokens,
			s.total_tokens, s.generation_duration_ms, s.status, s.error_message, s.created_at, s.updated_at
		FROM document_summaries s
		WHERE s.document_id = $1 AND s.document_id IN (SELECT id FROM documents WHERE user_id = $2)`

	summary := &Summary{}
	var summaryJSON []byte
	err := r.pool.QueryRow(ctx, query, documentID, userID).Scan(
		&summary.DocumentID, &summaryJSON, &summary.Provider, &summary.Model,
		&summary.InputTokens, &summary.OutputTokens, &summary.TotalTokens,
		&summary.GenerationDurationMs, &summary.Status, &summary.ErrorMessage,
		&summary.CreatedAt, &summary.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read summary of document %s for user %s: %w", documentID, userID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read summary of document %s for user %s: %w", documentID, userID, err)
	}

	if err := json.Unmarshal(summaryJSON, &summary.Summary); err != nil {
		return nil, fmt.Errorf("decode summary of document %s: %w", documentID, err)
	}

	// A row written outside Save can hold a summary Save would reject, so the stored payload is re-validated before it is returned.
	normalized, err := summary.Summary.Normalize()
	if err != nil {
		return nil, fmt.Errorf("validate stored summary of document %s: %w", documentID, err)
	}
	summary.Summary = normalized

	return summary, nil
}

// Normalize returns the summary ready for persistence, with entries trimmed, blanks dropped, and duplicates removed in order.
func (s StructuredSummary) Normalize() (StructuredSummary, error) {
	overview := strings.TrimSpace(s.Overview)
	if overview == "" {
		return StructuredSummary{}, errors.New("summary overview is required")
	}

	keyPoints, err := normalizeEntries(s.KeyPoints, "key_points")
	if err != nil {
		return StructuredSummary{}, err
	}
	importantFindings, err := normalizeEntries(s.ImportantFindings, "important_findings")
	if err != nil {
		return StructuredSummary{}, err
	}
	conclusions, err := normalizeEntries(s.Conclusions, "conclusions")
	if err != nil {
		return StructuredSummary{}, err
	}
	notableDetails, err := normalizeEntries(s.NotableDetails, "notable_details")
	if err != nil {
		return StructuredSummary{}, err
	}

	return StructuredSummary{
		Overview:          overview,
		KeyPoints:         keyPoints,
		ImportantFindings: importantFindings,
		Conclusions:       conclusions,
		NotableDetails:    notableDetails,
	}, nil
}

// normalizeEntries trims one summary array, drops blank and duplicate entries, and keeps the result non-nil so it encodes as a present array.
func normalizeEntries(entries []string, field string) ([]string, error) {
	if entries == nil {
		return nil, fmt.Errorf("summary %s is required", field)
	}

	normalized := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, duplicate := seen[entry]; duplicate {
			continue
		}
		seen[entry] = struct{}{}
		normalized = append(normalized, entry)
	}
	if len(normalized) > maxEntriesPerField {
		return nil, fmt.Errorf("summary %s exceeds %d entries", field, maxEntriesPerField)
	}

	return normalized, nil
}

// validateSaveParams rejects a result the summary row cannot hold, returning the normalized values to persist.
func validateSaveParams(params SaveParams) (SaveParams, error) {
	// Only a completed result may overwrite, so a failed regeneration can never replace a stored summary.
	if params.Status != StatusCompleted {
		return SaveParams{}, fmt.Errorf("summary status %q is not completed", params.Status)
	}

	summary, err := params.Summary.Normalize()
	if err != nil {
		return SaveParams{}, err
	}
	params.Summary = summary

	params.Provider = strings.TrimSpace(params.Provider)
	if params.Provider == "" {
		return SaveParams{}, errors.New("provider is required")
	}
	if utf8.RuneCountInString(params.Provider) > maxProviderLength {
		return SaveParams{}, fmt.Errorf("provider exceeds %d characters", maxProviderLength)
	}

	params.Model = strings.TrimSpace(params.Model)
	if params.Model == "" {
		return SaveParams{}, errors.New("model is required")
	}
	if utf8.RuneCountInString(params.Model) > maxModelLength {
		return SaveParams{}, fmt.Errorf("model exceeds %d characters", maxModelLength)
	}

	if err := validateTokenCount("input_tokens", params.InputTokens); err != nil {
		return SaveParams{}, err
	}
	if err := validateTokenCount("output_tokens", params.OutputTokens); err != nil {
		return SaveParams{}, err
	}
	if err := validateTokenCount("total_tokens", params.TotalTokens); err != nil {
		return SaveParams{}, err
	}
	if params.GenerationDurationMs < 0 {
		return SaveParams{}, errors.New("generation duration must not be negative")
	}

	return params, nil
}

// validateTokenCount rejects a negative token count, which the nullable columns reserve NULL to express as unknown.
func validateTokenCount(name string, tokens *int32) error {
	if tokens != nil && *tokens < 0 {
		return fmt.Errorf("%s must not be negative", name)
	}

	return nil
}
