package outbox

import (
	"context"
	"pinstack-relation-service/internal/domain/models"
	"time"
)

//go:generate mockery --name=OutboxRepository --output=../../../mocks --outpkg=mocks --case=underscore --with-expecter
type OutboxRepository interface {
	AddEvent(ctx context.Context, outbox model.OutboxEvent) error
	ClaimEvents(ctx context.Context, limit int, lease time.Duration) ([]model.OutboxEvent, error)
	UpdateEventStatus(ctx context.Context, eventID, attempt int64, status model.OutboxStatus) error
}
