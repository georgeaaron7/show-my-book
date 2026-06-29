package worker

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/services"
)

type ExpiryWorker struct {
	redis          *redis.Client
	bookingService *services.BookingService
	logger         *zap.Logger
}

func NewExpiryWorker(rdb *redis.Client, bs *services.BookingService, logger *zap.Logger) *ExpiryWorker {
	return &ExpiryWorker{
		redis:          rdb,
		bookingService: bs,
		logger:         logger,
	}
}

func (w *ExpiryWorker) Start(ctx context.Context) {
	w.logger.Info("starting expiry worker, listening for expired seat locks")

	w.configureRedisKeyspace(ctx)

	pubsub := w.redis.Subscribe(ctx, "__keyevent@0__:expired")
	defer pubsub.Close()

	ch := pubsub.Channel()

	for {
		select {
		case <-ctx.Done():
			w.logger.Info("expiry worker shutting down")
			return
		case msg := <-ch:
			w.handleExpiredKey(ctx, msg.Payload)
		}
	}
}

func (w *ExpiryWorker) configureRedisKeyspace(ctx context.Context) {
	if err := w.redis.ConfigSet(ctx, "notify-keyspace-events", "Ex").Err(); err != nil {
		w.logger.Warn("failed to set redis keyspace notifications (may already be set)", zap.Error(err))
	}
}

func (w *ExpiryWorker) handleExpiredKey(ctx context.Context, key string) {
	if !strings.HasPrefix(key, "seat_lock:") {
		return
	}

	seatIDStr := strings.TrimPrefix(key, "seat_lock:")
	seatID, err := uuid.Parse(seatIDStr)
	if err != nil {
		w.logger.Error("invalid seat ID in expired key", zap.String("key", key), zap.Error(err))
		return
	}

	w.logger.Info("detected expired seat lock", zap.String("seat_id", seatIDStr))

	releaseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := w.bookingService.ReleaseExpiredLock(releaseCtx, seatID); err != nil {
		w.logger.Error("failed to release expired lock",
			zap.String("seat_id", seatIDStr),
			zap.Error(err),
		)
	}
}
