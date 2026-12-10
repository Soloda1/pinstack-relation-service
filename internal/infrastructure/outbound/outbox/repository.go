package outbox

import (
	"context"
	"fmt"
	"log/slog"
	model "pinstack-relation-service/internal/domain/models"
	ports "pinstack-relation-service/internal/domain/ports/output"
	repository_postgres "pinstack-relation-service/internal/infrastructure/outbound/repository/postgres"
	"time"

	"github.com/jackc/pgx/v5"
)

type Repository struct {
	log     ports.Logger
	db      repository_postgres.PgDB
	metrics ports.MetricsProvider
}

func NewOutboxRepository(db repository_postgres.PgDB, log ports.Logger, metrics ports.MetricsProvider) *Repository {
	return &Repository{db: db, log: log, metrics: metrics}
}

func (r *Repository) AddEvent(ctx context.Context, outbox model.OutboxEvent) (err error) {
	start := time.Now()
	defer func() {
		r.metrics.IncrementOutboxOperations("add_event", err == nil)
		r.metrics.IncrementDatabaseQueries("outbox_add_event", err == nil)
		r.metrics.RecordDatabaseQueryDuration("outbox_add_event", time.Since(start))
	}()

	args := pgx.NamedArgs{
		"aggregate_id": outbox.AggregateID,
		"event_type":   outbox.EventType,
		"payload":      outbox.Payload,
	}

	query := `INSERT INTO outbox (aggregate_id, event_type, payload) VALUES (@aggregate_id, @event_type, @payload)`

	_, err = r.db.Exec(ctx, query, args)
	if err != nil {
		r.log.Error("Failed to add event to outbox", slog.String("error", err.Error()), slog.Int64("aggregate_id", outbox.AggregateID), slog.String("event_type", string(outbox.EventType)))
		return err
	}

	r.log.Info("Event added to outbox successfully", slog.Int64("aggregate_id", outbox.AggregateID), slog.String("event_type", string(outbox.EventType)))
	return nil
}

func (r *Repository) ClaimEvents(ctx context.Context, limit int, lease time.Duration) (events []model.OutboxEvent, err error) {
	start := time.Now()
	defer func() {
		r.metrics.IncrementOutboxOperations("claim_events", err == nil)
		r.metrics.IncrementDatabaseQueries("outbox_get_events", err == nil)
		r.metrics.RecordDatabaseQueryDuration("outbox_get_events", time.Since(start))
	}()

	query := `
        WITH candidates AS (
            SELECT id FROM outbox
            WHERE status IN ('new', 'pending', 'error') AND next_attempt_at <= NOW()
            ORDER BY next_attempt_at, id
            LIMIT @limit
            FOR UPDATE SKIP LOCKED
        )
        UPDATE outbox AS event
        SET status = 'pending', attempt = event.attempt + 1,
            next_attempt_at = NOW() + @lease_ms * INTERVAL '1 millisecond'
        FROM candidates
        WHERE event.id = candidates.id
        RETURNING event.id, event.aggregate_id, event.event_type, event.payload,
                  event.status, event.created_at, event.sent_at, event.attempt
    `
	args := pgx.NamedArgs{"limit": limit, "lease_ms": lease.Milliseconds()}

	rows, err := r.db.Query(ctx, query, args)
	if err != nil {
		r.log.Error("Failed to get events for processing", slog.String("error", err.Error()))
		return nil, err
	}
	defer rows.Close()

	var eventsList []model.OutboxEvent
	for rows.Next() {
		var event model.OutboxEvent
		if err := rows.Scan(
			&event.ID,
			&event.AggregateID,
			&event.EventType,
			&event.Payload,
			&event.Status,
			&event.CreatedAt,
			&event.SentAt,
			&event.Attempt,
		); err != nil {
			r.log.Error("Failed to scan event row", slog.String("error", err.Error()))
			return nil, err
		}
		eventsList = append(eventsList, event)
	}

	if err := rows.Err(); err != nil {
		r.log.Error("Error iterating over event rows", slog.String("error", err.Error()))
		return nil, err
	}

	return eventsList, nil
}

func (r *Repository) UpdateEventStatus(ctx context.Context, eventID, attempt int64, status model.OutboxStatus) (err error) {
	start := time.Now()
	defer func() {
		r.metrics.IncrementOutboxOperations("update_event_status", err == nil)
		r.metrics.IncrementDatabaseQueries("outbox_update_status", err == nil)
		r.metrics.RecordDatabaseQueryDuration("outbox_update_status", time.Since(start))
	}()

	// Only the worker that holds this attempt may change the result.
	query := `
        UPDATE outbox
        SET status = @status,
            sent_at = CASE WHEN @status = 'sent' THEN NOW() END,
            next_attempt_at = CASE WHEN @status = 'error' THEN NOW() + INTERVAL '5 seconds'
                                   ELSE next_attempt_at END
        WHERE id = @id AND status = 'pending' AND attempt = @attempt
    `
	result, err := r.db.Exec(ctx, query, pgx.NamedArgs{
		"id":      eventID,
		"attempt": attempt,
		"status":  status,
	})
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("outbox event %d attempt %d is no longer active", eventID, attempt)
	}
	return nil
}
