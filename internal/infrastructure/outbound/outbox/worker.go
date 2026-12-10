package outbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	model "pinstack-relation-service/internal/domain/models"
	ports "pinstack-relation-service/internal/domain/ports/output"
	"pinstack-relation-service/internal/domain/ports/output/kafka"
	outboxPort "pinstack-relation-service/internal/domain/ports/output/outbox"
	"pinstack-relation-service/internal/infrastructure/config"
)

type OutboxWorker struct {
	repo            outboxPort.OutboxRepository
	producer        kafka.KafkaProducer
	log             ports.Logger
	config          config.OutboxConfig
	deliveryTimeout time.Duration
	cancel          context.CancelFunc
	done            chan struct{}
	metrics         ports.MetricsProvider
}

func NewOutboxWorker(
	repo outboxPort.OutboxRepository,
	producer kafka.KafkaProducer,
	config config.OutboxConfig,
	deliveryTimeout time.Duration,
	log ports.Logger,
	metrics ports.MetricsProvider,
) *OutboxWorker {
	if deliveryTimeout <= 0 {
		deliveryTimeout = 30 * time.Second
	}
	return &OutboxWorker{
		repo:            repo,
		producer:        producer,
		config:          config,
		deliveryTimeout: deliveryTimeout,
		log:             log,
		done:            make(chan struct{}),
		metrics:         metrics,
	}
}

func (wp *OutboxWorker) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	wp.cancel = cancel

	go func() {
		defer close(wp.done)
		ticker := time.NewTicker(wp.config.TickInterval())
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				wp.processBatch(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (wp *OutboxWorker) Stop() {
	wp.cancel()
	<-wp.done
}

func (wp *OutboxWorker) processBatch(ctx context.Context) {
	lease := wp.deliveryTimeout + 30*time.Second
	for remaining := wp.config.BatchSize; remaining > 0 && ctx.Err() == nil; {
		limit := min(remaining, max(wp.config.Concurrency, 1))
		events, err := wp.repo.ClaimEvents(ctx, limit, lease)
		wp.metrics.IncrementOutboxOperations("get_batch", err == nil)
		if err != nil {
			wp.log.Error("Failed to claim outbox events", slog.String("error", err.Error()))
			return
		}

		// Claim only events that can start immediately, so queued work never loses its lease.
		var wg sync.WaitGroup
		for _, event := range events {
			wg.Add(1)
			go func() {
				defer wg.Done()
				wp.processEvent(ctx, event)
			}()
		}
		wg.Wait()
		if len(events) < limit {
			return
		}
		remaining -= len(events)
	}
}

func (wp *OutboxWorker) processEvent(ctx context.Context, event model.OutboxEvent) {
	start := time.Now()
	sendCtx, cancel := context.WithTimeout(ctx, wp.deliveryTimeout)
	result := <-wp.producer.SendMessage(sendCtx, event)
	cancel()

	status := model.OutboxStatusSent
	if result.Error != nil {
		status = model.OutboxStatusError
		wp.log.Warn("Failed to send event to Kafka", slog.Int64("event_id", event.ID), slog.String("error", result.Error.Error()))
	}
	wp.metrics.IncrementKafkaMessages(string(event.EventType), "produce", result.Error == nil)
	wp.metrics.RecordKafkaMessageDuration(string(event.EventType), "produce", time.Since(start))

	err := wp.repo.UpdateEventStatus(ctx, event.ID, event.Attempt, status)
	wp.metrics.IncrementOutboxOperations("process_event", result.Error == nil && err == nil)
	if err != nil {
		wp.log.Error("Failed to update outbox event status", slog.Int64("event_id", event.ID), slog.String("error", err.Error()))
	}
}
