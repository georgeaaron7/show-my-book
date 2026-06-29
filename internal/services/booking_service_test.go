package services_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/queries"
	"github.com/aarongeorge/bms-clone/internal/services"
)

func setupTestDB(t *testing.T) (*sql.DB, func()) {
	t.Helper()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://bms_user:bms_password@localhost:5433/bms_db?sslmode=disable"
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Skipf("postgres not available: %v", err)
	}

	if err := db.Ping(); err != nil {
		t.Skipf("postgres not reachable: %v", err)
	}

	return db, func() { db.Close() }
}

func setupTestRedis(t *testing.T) (*redis.Client, func()) {
	t.Helper()

	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Skipf("redis not available: %v", err)
	}

	return rdb, func() { rdb.Close() }
}

func seedTestData(t *testing.T, db *sql.DB) (userID uuid.UUID, showID uuid.UUID, seatID uuid.UUID) {
	t.Helper()

	userID = uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)`,
		userID, fmt.Sprintf("test_%s@example.com", userID.String()[:8]), "hash")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}

	eventID := uuid.New()
	_, err = db.Exec(`INSERT INTO events (id, title, venue) VALUES ($1, $2, $3)`,
		eventID, "Test Event", "Test Venue")
	if err != nil {
		t.Fatalf("seed event: %v", err)
	}

	showID = uuid.New()
	_, err = db.Exec(`INSERT INTO shows (id, event_id, start_time, end_time) VALUES ($1, $2, $3, $4)`,
		showID, eventID, time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))
	if err != nil {
		t.Fatalf("seed show: %v", err)
	}

	seatID = uuid.New()
	_, err = db.Exec(`INSERT INTO seats (id, show_id, seat_label, status) VALUES ($1, $2, $3, $4)`,
		seatID, showID, "A1", "available")
	if err != nil {
		t.Fatalf("seed seat: %v", err)
	}

	return userID, showID, seatID
}

func cleanupTestData(t *testing.T, db *sql.DB) {
	t.Helper()
	db.Exec(`DELETE FROM reservations`)
	db.Exec(`DELETE FROM seats`)
	db.Exec(`DELETE FROM shows`)
	db.Exec(`DELETE FROM events`)
	db.Exec(`DELETE FROM users`)
}

func TestConcurrentLockSameSeat(t *testing.T) {
	db, cleanupDB := setupTestDB(t)
	defer cleanupDB()

	rdb, cleanupRedis := setupTestRedis(t)
	defer cleanupRedis()

	cleanupTestData(t, db)

	q := queries.New(db)
	logger, _ := zap.NewDevelopment()
	bs := services.NewBookingService(db, q, rdb, logger, 5*time.Minute)

	_, _, seatID := seedTestData(t, db)

	numGoroutines := 100
	var wg sync.WaitGroup
	var successCount int64
	var failCount int64

	results := make([]error, numGoroutines)

	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()

			userID := uuid.New()
			db.Exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)`,
				userID, fmt.Sprintf("user_%d@example.com", idx), "hash")

			ctx := context.Background()
			_, err := bs.LockSeat(ctx, userID, seatID)
			results[idx] = err

			if err == nil {
				atomic.AddInt64(&successCount, 1)
			} else {
				atomic.AddInt64(&failCount, 1)
			}
		}(i)
	}

	wg.Wait()

	if successCount != 1 {
		t.Errorf("CRITICAL: expected exactly 1 successful lock, got %d (DOUBLE BOOKING DETECTED!)", successCount)
	}

	if failCount != int64(numGoroutines-1) {
		t.Errorf("expected %d failures, got %d", numGoroutines-1, failCount)
	}

	var seat queries.Seat
	err := db.QueryRow(`SELECT status, locked_by FROM seats WHERE id = $1`, seatID).Scan(&seat.Status, &seat.LockedBy)
	if err != nil {
		t.Fatalf("query seat: %v", err)
	}

	if seat.Status != "locked" {
		t.Errorf("expected seat status 'locked', got '%s'", seat.Status)
	}

	t.Logf("PASSED: %d goroutines competed, exactly 1 locked the seat, %d correctly rejected", successCount, failCount)
}

func TestLockConfirmFlow(t *testing.T) {
	db, cleanupDB := setupTestDB(t)
	defer cleanupDB()

	rdb, cleanupRedis := setupTestRedis(t)
	defer cleanupRedis()

	cleanupTestData(t, db)

	q := queries.New(db)
	logger, _ := zap.NewDevelopment()
	bs := services.NewBookingService(db, q, rdb, logger, 5*time.Minute)

	userID, _, seatID := seedTestData(t, db)

	ctx := context.Background()

	lockResult, err := bs.LockSeat(ctx, userID, seatID)
	if err != nil {
		t.Fatalf("lock seat: %v", err)
	}

	if lockResult.Seat.Status != "locked" {
		t.Errorf("expected locked status, got %s", lockResult.Seat.Status)
	}

	reservation, err := bs.ConfirmBooking(ctx, userID, seatID)
	if err != nil {
		t.Fatalf("confirm booking: %v", err)
	}

	if reservation.Status != "confirmed" {
		t.Errorf("expected confirmed status, got %s", reservation.Status)
	}

	var seat queries.Seat
	err = db.QueryRow(`SELECT status FROM seats WHERE id = $1`, seatID).Scan(&seat.Status)
	if err != nil {
		t.Fatalf("query seat: %v", err)
	}

	if seat.Status != "booked" {
		t.Errorf("expected booked status, got %s", seat.Status)
	}
}

func TestLockReleaseFlow(t *testing.T) {
	db, cleanupDB := setupTestDB(t)
	defer cleanupDB()

	rdb, cleanupRedis := setupTestRedis(t)
	defer cleanupRedis()

	cleanupTestData(t, db)

	q := queries.New(db)
	logger, _ := zap.NewDevelopment()
	bs := services.NewBookingService(db, q, rdb, logger, 5*time.Minute)

	userID, _, seatID := seedTestData(t, db)

	ctx := context.Background()

	_, err := bs.LockSeat(ctx, userID, seatID)
	if err != nil {
		t.Fatalf("lock seat: %v", err)
	}

	err = bs.ReleaseLock(ctx, userID, seatID)
	if err != nil {
		t.Fatalf("release lock: %v", err)
	}

	var seat queries.Seat
	err = db.QueryRow(`SELECT status, locked_by FROM seats WHERE id = $1`, seatID).Scan(&seat.Status, &seat.LockedBy)
	if err != nil {
		t.Fatalf("query seat: %v", err)
	}

	if seat.Status != "available" {
		t.Errorf("expected available status after release, got %s", seat.Status)
	}

	if seat.LockedBy.Valid {
		t.Errorf("expected locked_by to be null after release")
	}
}

func TestExpiredLockRelease(t *testing.T) {
	db, cleanupDB := setupTestDB(t)
	defer cleanupDB()

	rdb, cleanupRedis := setupTestRedis(t)
	defer cleanupRedis()

	cleanupTestData(t, db)

	q := queries.New(db)
	logger, _ := zap.NewDevelopment()
	bs := services.NewBookingService(db, q, rdb, logger, 5*time.Minute)

	userID, _, seatID := seedTestData(t, db)

	ctx := context.Background()

	_, err := bs.LockSeat(ctx, userID, seatID)
	if err != nil {
		t.Fatalf("lock seat: %v", err)
	}

	err = bs.ReleaseExpiredLock(ctx, seatID)
	if err != nil {
		t.Fatalf("release expired lock: %v", err)
	}

	var seat queries.Seat
	err = db.QueryRow(`SELECT status FROM seats WHERE id = $1`, seatID).Scan(&seat.Status)
	if err != nil {
		t.Fatalf("query seat: %v", err)
	}

	if seat.Status != "available" {
		t.Errorf("expected available status after expiry, got %s", seat.Status)
	}
}

func TestSecondUserCannotLockAlreadyLockedSeat(t *testing.T) {
	db, cleanupDB := setupTestDB(t)
	defer cleanupDB()

	rdb, cleanupRedis := setupTestRedis(t)
	defer cleanupRedis()

	cleanupTestData(t, db)

	q := queries.New(db)
	logger, _ := zap.NewDevelopment()
	bs := services.NewBookingService(db, q, rdb, logger, 5*time.Minute)

	user1 := uuid.New()
	user2 := uuid.New()
	db.Exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)`,
		user1, "user1@example.com", "hash")
	db.Exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)`,
		user2, "user2@example.com", "hash")

	_, _, seatID := seedTestData(t, db)

	ctx := context.Background()

	_, err := bs.LockSeat(ctx, user1, seatID)
	if err != nil {
		t.Fatalf("user1 lock seat: %v", err)
	}

	_, err = bs.LockSeat(ctx, user2, seatID)
	if err == nil {
		t.Fatal("CRITICAL: user2 should NOT be able to lock an already-locked seat")
	}

	if err != services.ErrSeatNotAvailable {
		t.Errorf("expected ErrSeatNotAvailable, got %v", err)
	}
}
