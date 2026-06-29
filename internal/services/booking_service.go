package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/queries"
)

var (
	ErrSeatNotAvailable  = errors.New("seat is not available")
	ErrSeatNotLocked     = errors.New("seat is not locked by you")
	ErrReservationNotFound = errors.New("reservation not found")
)

type BookingService struct {
	db           *sql.DB
	queries      *queries.Queries
	redis        *redis.Client
	logger       *zap.Logger
	lockDuration time.Duration
}

func NewBookingService(db *sql.DB, q *queries.Queries, rdb *redis.Client, logger *zap.Logger, lockDuration time.Duration) *BookingService {
	return &BookingService{
		db:           db,
		queries:      q,
		redis:        rdb,
		logger:       logger,
		lockDuration: lockDuration,
	}
}

type LockSeatResult struct {
	Seat          *queries.Seat        `json:"seat"`
	Reservation   *queries.Reservation `json:"reservation"`
	ExpiresAt     time.Time            `json:"expires_at"`
}

func (s *BookingService) LockSeat(ctx context.Context, userID, seatID uuid.UUID) (*LockSeatResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	q := s.queries.WithTx(tx)

	seat, err := q.GetSeatForUpdate(ctx, seatID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("seat not found")
		}
		return nil, fmt.Errorf("get seat for update: %w", err)
	}

	if seat.Status != "available" {
		return nil, ErrSeatNotAvailable
	}

	now := time.Now()

	lockedSeat, err := q.LockSeat(ctx, queries.LockSeatParams{
		ID:       seatID,
		LockedBy: uuid.NullUUID{UUID: userID, Valid: true},
		LockedAt: sql.NullTime{Time: now, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("lock seat: %w", err)
	}

	reservation, err := q.CreateReservation(ctx, queries.CreateReservationParams{
		UserID:   userID,
		SeatID:   seatID,
		ShowID:   seat.ShowID,
		Status:   "pending",
		LockedAt: now,
	})
	if err != nil {
		return nil, fmt.Errorf("create reservation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}

	expiresAt := now.Add(s.lockDuration)
	redisKey := fmt.Sprintf("seat_lock:%s", seatID.String())
	if err := s.redis.SetEx(ctx, redisKey, userID.String(), s.lockDuration).Err(); err != nil {
		s.logger.Error("failed to set redis TTL", zap.String("seat_id", seatID.String()), zap.Error(err))
	}

	s.logger.Info("seat locked",
		zap.String("seat_id", seatID.String()),
		zap.String("user_id", userID.String()),
		zap.Time("expires_at", expiresAt),
	)

	return &LockSeatResult{
		Seat:        &lockedSeat,
		Reservation: &reservation,
		ExpiresAt:   expiresAt,
	}, nil
}

func (s *BookingService) ConfirmBooking(ctx context.Context, userID, seatID uuid.UUID) (*queries.Reservation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	q := s.queries.WithTx(tx)

	seat, err := q.GetSeatForUpdate(ctx, seatID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("seat not found")
		}
		return nil, fmt.Errorf("get seat for update: %w", err)
	}

	if seat.Status != "locked" || !seat.LockedBy.Valid || seat.LockedBy.UUID != userID {
		return nil, ErrSeatNotLocked
	}

	confirmedSeat, err := q.ConfirmSeat(ctx, queries.ConfirmSeatParams{
		ID:       seatID,
		LockedBy: uuid.NullUUID{UUID: userID, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("confirm seat: %w", err)
	}
	_ = confirmedSeat

	reservation, err := q.GetReservationBySeatAndUser(ctx, queries.GetReservationBySeatAndUserParams{
		SeatID: seatID,
		UserID: userID,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrReservationNotFound
		}
		return nil, fmt.Errorf("get reservation: %w", err)
	}

	confirmedReservation, err := q.ConfirmReservation(ctx, reservation.ID)
	if err != nil {
		return nil, fmt.Errorf("confirm reservation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit tx: %w", err)
	}

	redisKey := fmt.Sprintf("seat_lock:%s", seatID.String())
	s.redis.Del(ctx, redisKey)

	s.logger.Info("booking confirmed",
		zap.String("seat_id", seatID.String()),
		zap.String("user_id", userID.String()),
		zap.String("reservation_id", confirmedReservation.ID.String()),
	)

	return &confirmedReservation, nil
}

func (s *BookingService) ReleaseLock(ctx context.Context, userID, seatID uuid.UUID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	q := s.queries.WithTx(tx)

	seat, err := q.GetSeatForUpdate(ctx, seatID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("seat not found")
		}
		return fmt.Errorf("get seat for update: %w", err)
	}

	if seat.Status != "locked" || !seat.LockedBy.Valid || seat.LockedBy.UUID != userID {
		return ErrSeatNotLocked
	}

	_, err = q.ReleaseLock(ctx, queries.ReleaseLockParams{
		ID:       seatID,
		LockedBy: uuid.NullUUID{UUID: userID, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("release lock: %w", err)
	}

	reservation, err := q.GetReservationBySeatAndUser(ctx, queries.GetReservationBySeatAndUserParams{
		SeatID: seatID,
		UserID: userID,
	})
	if err == nil {
		q.CancelReservation(ctx, reservation.ID)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}

	redisKey := fmt.Sprintf("seat_lock:%s", seatID.String())
	s.redis.Del(ctx, redisKey)

	s.logger.Info("lock released",
		zap.String("seat_id", seatID.String()),
		zap.String("user_id", userID.String()),
	)

	return nil
}

func (s *BookingService) ReleaseExpiredLock(ctx context.Context, seatID uuid.UUID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	q := s.queries.WithTx(tx)

	seat, err := q.GetSeatForUpdate(ctx, seatID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("get seat for update: %w", err)
	}

	if seat.Status != "locked" {
		return nil
	}

	_, err = q.ReleaseLockBySeat(ctx, seatID)
	if err != nil {
		return fmt.Errorf("release lock by seat: %w", err)
	}

	_, err = q.ExpireReservation(ctx, seatID)
	if err != nil {
		s.logger.Error("failed to expire reservation", zap.String("seat_id", seatID.String()), zap.Error(err))
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}

	s.logger.Info("expired lock released",
		zap.String("seat_id", seatID.String()),
	)

	return nil
}
