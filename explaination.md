# BMS Flash-Sale Engine — Complete Technical Deep Dive

## Table of Contents

1. [Project Overview](#1-project-overview)
2. [Architecture & System Design](#2-architecture--system-design)
3. [Tech Stack — Why Each Choice Matters](#3-tech-stack--why-each-choice-matters)
4. [Database Layer — The Heart of the System](#4-database-layer--the-heart-of-the-system)
5. [sqlc — Type-Safe SQL Without an ORM](#5-sqlc--type-safe-sql-without-an-orm)
6. [The Booking Engine — Pessimistic Locking Deep Dive](#6-the-booking-engine--pessimistic-locking-deep-dive)
7. [Redis TTL & Keyspace Notifications — The Expiry Engine](#7-redis-ttl--keyspace-notifications--the-expiry-engine)
8. [Authentication — JWT from Scratch](#8-authentication--jwt-from-scratch)
9. [HTTP Layer — Chi Router & Middleware Chain](#9-http-layer--chi-router--middleware-chain)
10. [Graceful Shutdown & Signal Handling](#10-graceful-shutdown--signal-handling)
11. [Connection Pooling & Performance Tuning](#11-connection-pooling--performance-tuning)
12. [Concurrency Testing — Proving Zero Double-Bookings](#12-concurrency-testing--proving-zero-double-bookings)
13. [ACID Compliance & Failure Scenarios](#13-acid-compliance--failure-scenarios)
14. [What Happens When Things Go Wrong](#14-what-happens-when-things-go-wrong)
15. [Interview Questions & Answers](#15-interview-questions--answers)
16. [GitHub Repo Showcase Guide](#16-github-repo-showcase-guide)

---

## 1. Project Overview

This is a **high-concurrency ticket booking API** that solves the classic "flash sale" problem: when thousands of users try to book the same seat simultaneously, how do you guarantee that exactly one user succeeds and no seat is ever double-booked?

The answer is a combination of:
- **PostgreSQL pessimistic row-level locks** (`SELECT ... FOR UPDATE`) — the database itself serializes concurrent access
- **Redis keyspace notifications** — an efficient event-driven expiry mechanism (no polling, no cron jobs)
- **Strict ACID transactions** — every state change is atomic or fully rolled back

### The Core Problem

Imagine a Taylor Swift concert goes on sale. 10,000 fans hit "Book Seat A1" at the exact same millisecond. Without proper concurrency control:
- Two users might both read "Seat A1 is available"
- Both write "Seat A1 is locked by me"
- The last write wins → one user paid for a seat they don't actually have
- This is a **race condition**, and it's the #1 bug in booking systems

### The Solution

PostgreSQL's `SELECT ... FOR UPDATE` acquires an **exclusive lock on the row**. When 100 concurrent transactions try to lock the same seat, they form a **queue at the database level**. The first one acquires the lock and proceeds. The other 99 **block and wait**. When the first transaction commits, the seat status changes to "locked". The next transaction in the queue acquires the lock, reads the updated row, sees status = "locked", and returns an error. This cascades until all 99 are rejected.

**Result: Exactly 1 success, 99 failures. Zero double-bookings.**

---

## 2. Architecture & System Design

### High-Level Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                        CLIENT (Browser/App)                      │
└───────────────────────────────┬─────────────────────────────────┘
                                │ HTTP/JSON
                                ▼
┌─────────────────────────────────────────────────────────────────┐
│                     GO HTTP SERVER (Chi Router)                  │
│  ┌──────────────┐  ┌──────────────┐  ┌───────────────────────┐  │
│  │ Auth Handler │  │Event Handler │  │   Booking Handler     │  │
│  │ (register,   │  │(CRUD events, │  │ (lock, confirm,       │  │
│  │  login)      │  │ shows, seats)│  │  release)             │  │
│  └──────┬───────┘  └──────┬───────┘  └───────────┬───────────┘  │
│         │                 │                       │              │
│         ▼                 ▼                       ▼              │
│  ┌──────────────┐  ┌──────────────┐  ┌───────────────────────┐  │
│  │ Auth Service │  │   Queries    │  │   Booking Service     │  │
│  │ (JWT, bcrypt)│  │  (sqlc-gen)  │  │ (tx management,       │  │
│  └──────┬───────┘  └──────┬───────┘  │  pessimistic locking) │  │
│         │                 │          └───────────┬───────────┘  │
└─────────┼─────────────────┼──────────────────────┼─────────────┘
          │                 │                      │
          ▼                 ▼                      ▼
┌──────────────────────────────────┐   ┌─────────────────────┐
│       PostgreSQL 15              │   │     Redis 7         │
│  ┌──────────────────────────┐    │   │  ┌───────────────┐  │
│  │ users, events, shows,    │    │   │  │ seat_lock:UUID│  │
│  │ seats, reservations      │    │   │  │ TTL = 5 min   │  │
│  │                          │    │   │  │               │  │
│  │ SELECT ... FOR UPDATE    │    │   │  │ Keyspace      │  │
│  │ (row-level exclusive     │    │   │  │ Notifications │  │
│  │  locks)                  │    │   │  │ (pub/sub)     │  │
│  └──────────────────────────┘    │   │  └───────┬───────┘  │
└──────────────────────────────────┘   └──────────┼──────────┘
                                                  │
                                                  ▼
                                        ┌─────────────────────┐
                                        │   Expiry Worker     │
                                        │   (goroutine)       │
                                        │                     │
                                        │  • Subscribes to    │
                                        │    __keyevent@0__:  │
                                        │    expired          │
                                        │  • Releases expired │
                                        │    locks in Postgres│
                                        └─────────────────────┘
```

### Request Flow — Locking a Seat

```
Client POST /seats/{id}/lock
        │
        ▼
   Chi Router
        │
        ▼
   JWT Middleware ──── validates Bearer token ──── extracts user_id
        │
        ▼
   BookingHandler.LockSeat()
        │
        ▼
   BookingService.LockSeat()
        │
        ├──── db.BeginTx()           ← Start transaction
        │
        ├──── queries.WithTx(tx)     ← Create transaction-scoped queries
        │
        ├──── GetSeatForUpdate()     ← SELECT ... FOR UPDATE (blocks here if contended)
        │
        ├──── Check status == "available"
        │
        ├──── LockSeat()             ← UPDATE seats SET status='locked' ...
        │
        ├──── CreateReservation()    ← INSERT INTO reservations ...
        │
        ├──── tx.Commit()            ← Atomically commit all changes
        │
        ├──── redis.SetEx()          ← Set 5-minute TTL key
        │
        └──── Return LockSeatResult
```

### Data Model

```
users (1) ──── (N) reservations (N) ──── (1) seats
                                              │
                                              │ (N:1)
                                              ▼
                  events (1) ──── (N) shows ────┘
```

- A **User** can have many **Reservations**
- A **Seat** can have many **Reservations** (over time, different shows)
- A **Show** has many **Seats** (the seating layout)
- An **Event** has many **Shows** (different dates/times)

---

## 3. Tech Stack — Why Each Choice Matters

### Go (1.26)

**Why Go?**
- **Goroutines**: The expiry worker runs as a lightweight goroutine. Go can spawn thousands of these with ~2KB stack each, compared to OS threads at ~1MB
- **`database/sql` standard library**: First-class transaction support with `BeginTx()`, `Commit()`, `Rollback()`. No ORM needed
- **Compilation to a single binary**: No runtime dependencies, no JVM, no Node modules. Deploy one binary
- **`context` package**: Every database call accepts a `context.Context`, enabling timeout propagation, cancellation, and deadline management across the entire call chain

### PostgreSQL 15

**Why PostgreSQL over MySQL?**
- **`SELECT ... FOR UPDATE`**: Both support it, but PostgreSQL has more predictable lock behavior and better MVCC (Multi-Version Concurrency Control)
- **`CHECK` constraints**: Native enum-like validation at the database level (`status IN ('available', 'locked', 'booked')`)
- **`gen_random_uuid()`**: Built-in UUID generation (no extension needed in PG13+)
- **`TIMESTAMPTZ`**: Timezone-aware timestamps prevent DST bugs
- **`NULL` handling with `sql.Null*` types**: PostgreSQL's strict NULL semantics map cleanly to Go's nullable types

### Redis 7

**Why Redis for expiry?**
- **TTL (Time-To-Live)**: Redis natively supports key expiration with sub-second precision. When a key expires, Redis fires a keyspace notification
- **Keyspace notifications**: Redis pub/sub channel `__keyevent@0__:expired` emits an event the moment a key expires. This is **event-driven**, not polling-based
- **In-memory speed**: Setting/checking/deleting a key is O(1) — microseconds, not milliseconds

**Why not just use PostgreSQL for expiry?**
You could run a cron job: `UPDATE seats SET status='available' WHERE status='locked' AND locked_at < NOW() - INTERVAL '5 minutes'`. But:
- This **polls** the database every N seconds (wasteful)
- There's a **gap** between when the lock should expire and when the cron runs
- Under high load, the cron query itself becomes a bottleneck

Redis solves all three: exact expiry time, event-driven notification, zero database overhead.

### sqlc

**Why sqlc instead of GORM/sqlx?**
- **Zero runtime overhead**: sqlc generates plain Go code at compile time. No reflection, no query building, no ORM magic
- **Type safety**: Every query parameter and return type is a Go struct. If you change a column type, the generated code changes, and your code won't compile until you fix it
- **Raw SQL**: You write the actual SQL. You control the query plan, the indexes, the lock behavior. An ORM would abstract this away and potentially generate suboptimal queries
- **`WithTx()` method**: The generated `Queries` struct has a `WithTx(tx *sql.Tx)` method that returns a new `Queries` scoped to the transaction. This is how we execute transactional queries

### Chi Router

**Why Chi?**
- **Standard library compatible**: Uses `net/http` handlers, no custom framework types
- **URL parameters**: `chi.URLParam(r, "id")` extracts path parameters cleanly
- **Middleware chaining**: `r.Use(middleware.Logger)`, `r.Use(JWTAuth(...))` — composable middleware stack
- **Route grouping**: `r.Group(func(r chi.Router) { r.Use(JWTAuth(...)) })` applies middleware to a subset of routes

---

## 4. Database Layer — The Heart of the System

### Schema Design

#### Users Table
```sql
CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email VARCHAR(255) UNIQUE NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```
- **UUID primary key**: Prevents enumeration attacks (can't guess `user_id=2`), works better in distributed systems than auto-increment integers
- **UNIQUE constraint on email**: Database-level guarantee that no two users share an email. The application checks for unique violation errors to return a friendly message
- **password_hash**: We never store plaintext passwords. bcrypt hashes are irreversible

#### Events Table
```sql
CREATE TABLE events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    title VARCHAR(255) NOT NULL,
    description TEXT,
    venue VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```
- An event is the "thing" — a concert, a sports game, a theater show
- Multiple shows can exist for one event (e.g., "Taylor Swift" at "MSG" on July 1, July 2, July 3)

#### Shows Table
```sql
CREATE TABLE shows (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    start_time TIMESTAMPTZ NOT NULL,
    end_time TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```
- **Foreign key with CASCADE delete**: If an event is deleted, all its shows are automatically deleted
- **start_time / end_time**: Define when the show happens

#### Seats Table — The Critical Table
```sql
CREATE TABLE seats (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    show_id UUID NOT NULL REFERENCES shows(id) ON DELETE CASCADE,
    seat_label VARCHAR(10) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'available'
        CHECK (status IN ('available', 'locked', 'booked')),
    locked_by UUID REFERENCES users(id),
    locked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(show_id, seat_label)
);
```

**This is the most important table in the system.** Let's break it down:

- **`status` with CHECK constraint**: The database itself enforces that status can only be one of three values. Even if application code has a bug and tries to set `status = 'flying'`, the database rejects it. This is **defense in depth**
- **`locked_by`**: Nullable UUID referencing the user who holds the lock. NULL when the seat is available or booked
- **`locked_at`**: Timestamp of when the lock was acquired. Used by the expiry worker to determine if a lock has exceeded the 5-minute window
- **`UNIQUE(show_id, seat_label)`**: Prevents duplicate seats. You can't have two "A1" seats for the same show

**Seat State Machine:**
```
                 LockSeat()           ConfirmBooking()
[available] ──────────────────► [locked] ──────────────────► [booked]
     ▲                            │
     │    ReleaseLock()           │
     └────────────────────────────┘
     │                            │
     │    ReleaseExpiredLock()    │
     └────────────────────────────┘
```

#### Reservations Table
```sql
CREATE TABLE reservations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id),
    seat_id UUID NOT NULL REFERENCES seats(id),
    show_id UUID NOT NULL REFERENCES shows(id),
    status VARCHAR(20) NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'confirmed', 'expired', 'cancelled')),
    locked_at TIMESTAMPTZ NOT NULL,
    confirmed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

- **Audit trail**: Every booking attempt creates a reservation record, even if it expires or is cancelled
- **Status lifecycle**: `pending` → `confirmed` (user paid) or `pending` → `expired` (lock expired) or `pending` → `cancelled` (user released manually)

### Indexes — Query Performance

```sql
CREATE INDEX idx_seats_show_status ON seats(show_id, status);
CREATE INDEX idx_seats_locked_by ON seats(locked_by) WHERE locked_by IS NOT NULL;
CREATE INDEX idx_reservations_user ON reservations(user_id);
CREATE INDEX idx_reservations_show ON reservations(show_id);
CREATE INDEX idx_reservations_seat ON reservations(seat_id);
```

- **`idx_seats_show_status`**: Composite index for "show me all available seats for show X". This is the seat map query
- **`idx_seats_locked_by`**: Partial index — only indexes rows where `locked_by IS NOT NULL`. Saves space since most seats are "available" (NULL locked_by)
- **Reservation indexes**: Speed up "show me all reservations for user X" and "find the pending reservation for seat Y and user Z"

---

## 5. sqlc — Type-Safe SQL Without an ORM

### What sqlc Does

You write raw SQL in `.sql` files:

```sql
-- name: GetSeatForUpdate :one
SELECT * FROM seats WHERE id = $1 FOR UPDATE;
```

sqlc reads this and generates:

```go
const getSeatForUpdate = `SELECT id, show_id, seat_label, status, locked_by, locked_at, created_at FROM seats WHERE id = $1 FOR UPDATE`

func (q *Queries) GetSeatForUpdate(ctx context.Context, id uuid.UUID) (Seat, error) {
    row := q.db.QueryRowContext(ctx, getSeatForUpdate, id)
    var i Seat
    err := row.Scan(&i.ID, &i.ShowID, &i.SeatLabel, &i.Status, &i.LockedBy, &i.LockedAt, &i.CreatedAt)
    return i, err
}
```

### The DBTX Interface

```go
type DBTX interface {
    ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
    PrepareContext(context.Context, string) (*sql.Stmt, error)
    QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error)
    QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}
```

Both `*sql.DB` and `*sql.Tx` implement this interface. This is how sqlc supports transactions:

```go
q := queries.New(db)        // Uses *sql.DB (no transaction)
q := queries.WithTx(tx)     // Uses *sql.Tx (within transaction)
```

The same generated function works in both contexts. This is **interface-based polymorphism** — a core Go pattern.

### sqlc.yaml Configuration

```yaml
version: "2"
sql:
  - engine: "postgresql"
    queries: "sqlc/queries/"
    schema: "migrations/"
    gen:
      go:
        package: "queries"
        out: "internal/queries"
        sql_package: "database/sql"
        emit_json_tags: true
        emit_empty_slices: true
```

- **`sql_package: "database/sql"`**: Uses the standard library, not pgx-specific types
- **`emit_json_tags: true`**: Adds `json:"..."` tags to generated structs for HTTP serialization
- **`emit_empty_slices: true`**: Returns `[]Seat{}` instead of `nil` for empty results (prevents `null` in JSON responses)

### Why This Matters for Interviews

When an interviewer asks "why not use GORM?", you can explain:
1. GORM generates queries at runtime using reflection — slower
2. GORM's locking support is limited — `db.Clauses(clause.Locking{Strength: "UPDATE"})` is clunky and not type-safe
3. With sqlc, you see the exact SQL that runs. No hidden N+1 queries, no unexpected JOINs
4. sqlc catches SQL errors at compile time (via `sqlc generate`), not at runtime

---

## 6. The Booking Engine — Pessimistic Locking Deep Dive

### The LockSeat Flow — Step by Step

```go
func (s *BookingService) LockSeat(ctx context.Context, userID, seatID uuid.UUID) (*LockSeatResult, error) {
    // Step 1: Begin transaction
    tx, err := s.db.BeginTx(ctx, nil)
    if err != nil {
        return nil, fmt.Errorf("begin tx: %w", err)
    }
    defer tx.Rollback()  // Safety net — always deferred

    // Step 2: Create transaction-scoped queries
    q := s.queries.WithTx(tx)

    // Step 3: Acquire row-level lock (THE CRITICAL LINE)
    seat, err := q.GetSeatForUpdate(ctx, seatID)
    // ↑ This executes: SELECT * FROM seats WHERE id = $1 FOR UPDATE
    // If another transaction holds the lock, this BLOCKS until the lock is released

    // Step 4: Validate seat is available
    if seat.Status != "available" {
        return nil, ErrSeatNotAvailable
    }

    // Step 5: Update seat status to locked
    lockedSeat, err := q.LockSeat(ctx, queries.LockSeatParams{
        ID:       seatID,
        LockedBy: uuid.NullUUID{UUID: userID, Valid: true},
        LockedAt: sql.NullTime{Time: now, Valid: true},
    })

    // Step 6: Create reservation record
    reservation, err := q.CreateReservation(ctx, ...)

    // Step 7: Commit — makes all changes visible to other transactions
    if err := tx.Commit(); err != nil {
        return nil, fmt.Errorf("commit tx: %w", err)
    }

    // Step 8: Set Redis TTL (OUTSIDE the transaction)
    redisKey := fmt.Sprintf("seat_lock:%s", seatID.String())
    s.redis.SetEx(ctx, redisKey, userID.String(), s.lockDuration)

    return &LockSeatResult{...}, nil
}
```

### Why `defer tx.Rollback()` is Safe

This is a common interview question. `defer tx.Rollback()` runs when the function returns. But we call `tx.Commit()` before returning. So what happens?

- If `Commit()` succeeds, the transaction is already done. Calling `Rollback()` after `Commit()` is a no-op — `database/sql` returns `sql.ErrTxDone` which we ignore
- If `Commit()` is never reached (due to an error), `Rollback()` cleans up the transaction

This is the **defer-until-success** pattern. The `defer` is a safety net, not the primary cleanup mechanism.

### What `SELECT ... FOR UPDATE` Actually Does

When PostgreSQL executes `SELECT * FROM seats WHERE id = $1 FOR UPDATE`:

1. It reads the row (just like a normal SELECT)
2. It acquires an **exclusive lock** on that row
3. Any other transaction that tries to `SELECT ... FOR UPDATE` on the same row **blocks** (waits in a queue)
4. The lock is held until the transaction ends (COMMIT or ROLLBACK)
5. Other transactions doing regular `SELECT` (without FOR UPDATE) can still read the row — they see the old version (MVCC)

**Lock Queue Visualization:**
```
Time ──────────────────────────────────────────────────────────►

T1: BEGIN → SELECT FOR UPDATE [GOT LOCK] → UPDATE → COMMIT
T2: BEGIN → SELECT FOR UPDATE [WAITING...........] → [GOT LOCK] → sees "locked" → returns error → ROLLBACK
T3: BEGIN → SELECT FOR UPDATE [WAITING.........................] → [GOT LOCK] → sees "locked" → returns error → ROLLBACK
```

### Why Redis is Outside the Transaction

The Redis `SetEx` call happens **after** `tx.Commit()`. This is intentional:

1. If we set the Redis key before committing, and the commit fails, we'd have a Redis key pointing to a lock that doesn't exist in Postgres
2. If the Redis call fails, the Postgres transaction is already committed. The lock exists in Postgres but has no TTL in Redis. This is acceptable because:
   - The lock still works (Postgres is the source of truth)
   - The expiry worker can be supplemented with a fallback polling mechanism
   - We log the error for investigation

**Postgres is always the source of truth. Redis is an optimization layer.**

### The ConfirmBooking Flow

```go
func (s *BookingService) ConfirmBooking(ctx context.Context, userID, seatID uuid.UUID) (*queries.Reservation, error) {
    tx, err := s.db.BeginTx(ctx, nil)
    defer tx.Rollback()
    q := s.queries.WithTx(tx)

    // Re-acquire the lock (another transaction might be trying to confirm simultaneously)
    seat, err := q.GetSeatForUpdate(ctx, seatID)

    // Verify the seat is locked by THIS user
    if seat.Status != "locked" || !seat.LockedBy.Valid || seat.LockedBy.UUID != userID {
        return nil, ErrSeatNotLocked
    }

    // Mark seat as booked
    q.ConfirmSeat(ctx, ...)

    // Find and confirm the reservation
    reservation, _ := q.GetReservationBySeatAndUser(ctx, ...)
    q.ConfirmReservation(ctx, reservation.ID)

    tx.Commit()

    // Remove Redis key (no longer needed)
    s.redis.Del(ctx, redisKey)
}
```

**Why do we need `SELECT ... FOR UPDATE` again in ConfirmBooking?**

Imagine two requests arrive simultaneously:
- Request A: "Confirm booking for seat X"
- Request B: "Release lock for seat X" (user changed their mind)

Without `FOR UPDATE`, both could read `status = "locked"` and proceed. With `FOR UPDATE`, they serialize. One commits first, the other sees the updated state and handles it correctly.

### The ReleaseExpiredLock Flow

This is called by the expiry worker when a Redis key expires:

```go
func (s *BookingService) ReleaseExpiredLock(ctx context.Context, seatID uuid.UUID) error {
    tx, err := s.db.BeginTx(ctx, nil)
    defer tx.Rollback()
    q := s.queries.WithTx(tx)

    seat, err := q.GetSeatForUpdate(ctx, seatID)

    // Idempotency check — if already released, do nothing
    if seat.Status != "locked" {
        return nil
    }

    // Release the lock (no user check needed — this is system-initiated)
    q.ReleaseLockBySeat(ctx, seatID)

    // Mark reservation as expired
    q.ExpireReservation(ctx, seatID)

    tx.Commit()
}
```

**Key design decision**: `ReleaseLockBySeat` doesn't check `locked_by`. This is intentional — the expiry worker is a system process that releases locks regardless of which user holds them.

---

## 7. Redis TTL & Keyspace Notifications — The Expiry Engine

### How Redis TTL Works

When we call `redis.SetEx(ctx, "seat_lock:uuid", "user_uuid", 5*time.Minute)`:

1. Redis stores the key-value pair in memory
2. Redis starts a countdown timer (300 seconds)
3. When the timer reaches zero, Redis **deletes the key**
4. If keyspace notifications are enabled, Redis **publishes an event** to the `__keyevent@0__:expired` channel

### Keyspace Notifications

Redis keyspace notifications are configured with `CONFIG SET notify-keyspace-events Ex`:
- **E** = Enable keyevent events (events like expired, evicted, set, del)
- **x** = Only expire events

The channel name `__keyevent@0__:expired` breaks down as:
- `__keyevent` = This is a key event notification
- `@0` = For database 0 (the default Redis database)
- `__expired` = The event type is key expiration

### The Expiry Worker

```go
func (w *ExpiryWorker) Start(ctx context.Context) {
    w.configureRedisKeyspace(ctx)

    pubsub := w.redis.Subscribe(ctx, "__keyevent@0__:expired")
    defer pubsub.Close()

    ch := pubsub.Channel()

    for {
        select {
        case <-ctx.Done():
            return  // Graceful shutdown
        case msg := <-ch:
            w.handleExpiredKey(ctx, msg.Payload)
        }
    }
}
```

**Why `select` with `ctx.Done()`?**

The `select` statement listens on multiple channels simultaneously:
- `ctx.Done()` — fires when the application is shutting down
- `ch` — fires when a Redis key expires

This allows the worker to respond to both events without blocking on either.

### Why Event-Driven Over Polling

**Polling approach (BAD):**
```sql
-- Runs every 10 seconds
UPDATE seats SET status = 'available'
WHERE status = 'locked' AND locked_at < NOW() - INTERVAL '5 minutes';
```
Problems:
- Wastes database CPU every 10 seconds even when nothing expired
- Up to 10-second delay between expiry and release
- Under high load, this query scans all locked seats

**Event-driven approach (OUR APPROACH):**
- Redis fires an event at the exact moment of expiry (millisecond precision)
- The worker only does work when there's actually an expired lock
- Zero database overhead when nothing is expiring

### Redis Failure Handling

If Redis goes down:
- Locks still work (Postgres is the source of truth)
- New locks can't set TTL keys (logged as errors)
- Expired locks won't be auto-released

**Fallback**: A periodic polling job can be added as a safety net:
```go
// Run every 30 seconds as a fallback
func (w *ExpiryWorker) pollExpiredLocks(ctx context.Context) {
    q := w.queries
    seats, _ := q.FindExpiredLocks(ctx)
    for _, seat := range seats {
        w.bookingService.ReleaseExpiredLock(ctx, seat.ID)
    }
}
```

---

## 8. Authentication — JWT from Scratch

### Registration Flow

```
Client → POST /register {email, password}
        │
        ▼
   bcrypt.GenerateFromPassword(password, DefaultCost)
        │  ← Hashes password with random salt (cost factor 10)
        ▼
   queries.CreateUser(email, hash)
        │  ← INSERT INTO users ...
        │  ← UNIQUE constraint prevents duplicate emails
        ▼
   generateToken(user)
        │  ← Creates JWT with user_id, email, exp, iat claims
        │  ← Signs with HS256 + secret key
        ▼
   Return {token, user_id, email, expires_at}
```

### JWT Token Structure

```
Header:  {"alg": "HS256", "typ": "JWT"}
Payload: {"user_id": "uuid", "email": "user@example.com", "exp": 1782812161, "iat": 1782725761}
Signature: HMACSHA256(base64(header) + "." + base64(payload), secret_key)
```

### Token Validation

```go
func (s *AuthService) ValidateToken(tokenString string) (uuid.UUID, error) {
    token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
        // CRITICAL: Verify the signing algorithm is HMAC
        if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
            return nil, errors.New("unexpected signing method")
        }
        return []byte(s.jwtSecret), nil
    })
    // ... extract user_id from claims
}
```

**Why check the signing method?** This prevents the "algorithm confusion" attack where an attacker sends a token signed with `alg: none` or switches from HMAC to RSA with the public key as the HMAC secret.

### The Middleware

```go
func JWTAuth(authService *services.AuthService) func(http.Handler) http.Handler {
    return func(next http.Handler) http.Handler {
        return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
            // Extract "Bearer <token>"
            // Validate token → get user_id
            // Inject user_id into context
            ctx := context.WithValue(r.Context(), UserIDKey, userID)
            next.ServeHTTP(w, r.WithContext(ctx))
        })
    }
}
```

This is a **middleware factory** — a function that returns a middleware. The outer function takes the `authService` dependency, and returns the actual middleware function that wraps the next handler.

---

## 9. HTTP Layer — Chi Router & Middleware Chain

### Middleware Execution Order

```
Request → RequestID → RealIP → Logger → Recoverer → Timeout → [Route-specific: JWTAuth] → Handler
```

1. **RequestID**: Generates a unique ID for each request (for tracing)
2. **RealIP**: Extracts the real client IP from X-Forwarded-For headers (behind load balancer)
3. **Logger**: Logs method, path, status, duration for every request
4. **Recoverer**: Catches panics and returns 500 instead of crashing the server
5. **Timeout**: Cancels the request context after 30 seconds
6. **JWTAuth**: Only applied to protected routes via `r.Group()`

### Route Structure

```
/health                                    → Health check (no auth)
/api/v1/register                           → Register (no auth)
/api/v1/login                              → Login (no auth)
/api/v1/events          [POST, GET]        → Create/List events (auth required)
/api/v1/events/{id}     [GET, DELETE]      → Get/Delete event (auth required)
/api/v1/shows           [POST]             → Create show (auth required)
/api/v1/shows/{id}      [GET]              → Get show (auth required)
/api/v1/shows/event/{eventID} [GET]        → List shows by event (auth required)
/api/v1/shows/{showID}/seats [POST, GET]   → Create/List seats (auth required)
/api/v1/seats/{id}      [GET]              → Get seat details (auth required)
/api/v1/seats/{id}/lock    [POST]          → Lock seat (auth required)
/api/v1/seats/{id}/confirm [POST]          → Confirm booking (auth required)
/api/v1/seats/{id}/release [POST]          → Release lock (auth required)
```

---

## 10. Graceful Shutdown & Signal Handling

```go
// Start server in a goroutine
go func() {
    srv.ListenAndServe()
}()

// Wait for SIGINT (Ctrl+C) or SIGTERM (docker stop, k8s)
quit := make(chan os.Signal, 1)
signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
<-quit  // Blocks here until signal received

// Cancel the expiry worker's context
cancel()

// Gracefully shut down the HTTP server (drains in-flight requests)
shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
defer shutdownCancel()
srv.Shutdown(shutdownCtx)
```

**Why is this important?**
- Without graceful shutdown, in-flight requests are killed mid-transaction
- A lock could be partially written (seat locked but no reservation created)
- The `defer tx.Rollback()` in the booking service prevents this at the database level
- But `Shutdown()` ensures we wait for in-flight requests to complete before exiting

**The `cancel()` call** propagates to the expiry worker's context, causing `ctx.Done()` to fire in the `select` statement, cleanly stopping the worker.

---

## 11. Connection Pooling & Performance Tuning

### PostgreSQL Connection Pool

```go
db.SetMaxOpenConns(50)       // Maximum 50 concurrent connections
db.SetMaxIdleConns(10)       // Keep 10 idle connections ready
db.SetConnMaxLifetime(5 * time.Minute)  // Recycle connections every 5 minutes
```

**Why these values?**
- **MaxOpenConns = 50**: PostgreSQL's default `max_connections` is 100. With multiple API instances, 50 per instance prevents connection exhaustion
- **MaxIdleConns = 10**: Keeping some idle connections avoids the overhead of establishing new TCP connections for every request
- **ConnMaxLifetime = 5min**: Prevents stale connections. PostgreSQL might close idle connections after `idle_in_transaction_session_timeout`

### Redis Connection Pool

```go
rdb := redis.NewClient(&redis.Options{
    Addr:         redisURL,
    DialTimeout:  5 * time.Second,
    ReadTimeout:  3 * time.Second,
    WriteTimeout: 3 * time.Second,
    PoolSize:     20,
})
```

- **PoolSize = 20**: Each goroutine handling a request needs at most 1 Redis connection (for SetEx or Del)
- **Timeouts**: Prevent a slow Redis from blocking the entire request

---

## 12. Concurrency Testing — Proving Zero Double-Bookings

### The Test

```go
func TestConcurrentLockSameSeat(t *testing.T) {
    // Setup: 1 seat, 100 goroutines, each with a unique user
    numGoroutines := 100
    var wg sync.WaitGroup
    var successCount int64  // atomic counter

    for i := 0; i < numGoroutines; i++ {
        wg.Add(1)
        go func(idx int) {
            defer wg.Done()
            userID := uuid.New()  // Each goroutine is a different user
            _, err := bs.LockSeat(ctx, userID, seatID)
            if err == nil {
                atomic.AddInt64(&successCount, 1)
            }
        }(i)
    }

    wg.Wait()

    // ASSERTION: Exactly 1 succeeded
    if successCount != 1 {
        t.Errorf("DOUBLE BOOKING DETECTED! %d goroutines locked the same seat", successCount)
    }
}
```

### Why `atomic.AddInt64`?

Multiple goroutines increment `successCount` concurrently. Without atomic operations, this would be a **data race** — two goroutines reading the same memory location simultaneously, leading to lost updates. The `-race` flag in `go test -race` detects this.

### Test Results

```
=== RUN   TestConcurrentLockSameSeat
INFO  seat locked  {"seat_id": "08f4...", "user_id": "352f...", "expires_at": "..."}
    PASSED: 100 goroutines competed, exactly 1 locked the seat, 99 correctly rejected
--- PASS: TestConcurrentLockSameSeat (0.23s)
```

100 goroutines, all hitting the same seat at the same time, and exactly 1 succeeds. This is the proof that the system works.

---

## 13. ACID Compliance & Failure Scenarios

### Atomicity

**Scenario**: Server crashes between `LockSeat()` and `CreateReservation()`

```
BEGIN
  UPDATE seats SET status = 'locked' ...   ✓ committed to WAL
  ← SERVER CRASHES HERE
  INSERT INTO reservations ...             ✗ never executed
COMMIT                                     ✗ never reached
```

**What happens?**
- PostgreSQL's WAL (Write-Ahead Log) ensures that uncommitted changes are rolled back on recovery
- The seat remains "available" because the transaction never committed
- The `defer tx.Rollback()` ensures cleanup even if the Go process crashes

### Consistency

**Scenario**: Application tries to set `status = 'invalid_status'`

**What happens?**
- The CHECK constraint `CHECK (status IN ('available', 'locked', 'booked'))` rejects the update
- PostgreSQL returns an error
- The transaction rolls back
- The seat remains in its previous valid state

### Isolation

**Scenario**: Two transactions read the same seat simultaneously

**What happens?**
- Transaction A: `SELECT ... FOR UPDATE` → gets the lock, reads the row
- Transaction B: `SELECT ... FOR UPDATE` → **blocks** (waits for A to finish)
- Transaction A: `UPDATE seats SET status = 'locked'` → `COMMIT`
- Transaction B: Now gets the lock, reads the **updated** row → sees `status = 'locked'` → returns error

This is **Read Committed** isolation level (PostgreSQL's default). Each statement sees a snapshot of the database as of the start of that statement.

### Durability

**Scenario**: Power failure immediately after `COMMIT`

**What happens?**
- PostgreSQL writes to the WAL before acknowledging the commit
- On recovery, PostgreSQL replays the WAL to restore committed transactions
- The seat lock is preserved — no data loss

---

## 14. What Happens When Things Go Wrong

### Scenario 1: Redis Goes Down

| Component | Impact | Recovery |
|-----------|--------|----------|
| Lock acquisition | Redis SetEx fails (logged) | Lock still works in Postgres |
| Confirm booking | Redis Del fails (no-op) | No impact |
| Expiry worker | Subscription lost | Worker reconnects on next event |
| Lock expiry | No auto-release | Fallback: manual or polling cleanup |

### Scenario 2: PostgreSQL Goes Down

| Component | Impact | Recovery |
|-----------|--------|----------|
| All operations | All queries fail | Return 500 to client |
| Expiry worker | Can't release locks | Worker waits for reconnection |
| Redis keys | Still exist with TTL | Keys expire but no Postgres to update |

### Scenario 3: Network Partition Between Go and Redis

- Lock acquisition succeeds in Postgres but Redis SetEx times out
- The lock is valid in Postgres but has no TTL in Redis
- The seat stays locked until:
  - User manually releases it
  - User confirms the booking
  - A fallback polling job detects the stale lock

### Scenario 4: Two Confirm Requests for the Same Seat

```
Request A: POST /seats/{id}/confirm  (User X)
Request B: POST /seats/{id}/confirm  (User X — duplicate click)
```

- Both enter `ConfirmBooking()`
- Both call `SELECT ... FOR UPDATE` → one blocks
- Request A commits: seat → "booked", reservation → "confirmed"
- Request B unblocks: reads `status = "booked"` → fails the `status != "locked"` check → returns `ErrSeatNotLocked`

**Result: Idempotent behavior. The second request is safely rejected.**

---

## 15. Interview Questions & Answers

### System Design Questions

**Q1: How do you prevent double-bookings?**

> I use PostgreSQL's pessimistic row-level locking with `SELECT ... FOR UPDATE`. When multiple transactions try to lock the same seat, they queue at the database level. The first transaction acquires the lock, updates the seat status, and commits. Subsequent transactions read the updated status and return an error. I verified this with a concurrency test: 100 goroutines competing for the same seat, exactly 1 succeeds.

**Follow-up: Why pessimistic locking over optimistic locking?**

> Optimistic locking (using a version column) would require retry logic. In a flash sale scenario, 99 out of 100 users would fail and need to retry, creating a thundering herd problem. Pessimistic locking queues them at the database level — each user gets a deterministic result immediately.

**Follow-up: What's the performance cost of `SELECT ... FOR UPDATE`?**

> It serializes access to a single row. For a single seat, this is fine — there's only one lock to acquire. The contention is per-seat, not global. Different seats can be locked concurrently because they're different rows. The throughput bottleneck is per-seat, not system-wide.

---

**Q2: How does the 5-minute lock expiry work?**

> When a seat is locked, I set a Redis key with a 5-minute TTL. Redis keyspace notifications fire an event when the key expires. A background Go goroutine subscribes to the `__keyevent@0__:expired` channel and releases the lock in PostgreSQL when it receives the event. This is event-driven, not polling-based — zero database overhead when nothing is expiring.

**Follow-up: What if Redis goes down?**

> PostgreSQL is the source of truth. Locks still work without Redis. The only impact is that expired locks won't be auto-released. I'd add a fallback polling job as a safety net: `UPDATE seats SET status = 'available' WHERE status = 'locked' AND locked_at < NOW() - INTERVAL '5 minutes'` running every 30 seconds.

**Follow-up: Why not just use PostgreSQL for expiry?**

> A cron job polling every N seconds has two problems: (1) up to N-second delay between expiry and release, and (2) the query scans all locked seats under load. Redis gives millisecond-precision expiry with zero database overhead.

---

**Q3: Why sqlc instead of GORM?**

> sqlc generates type-safe Go code from raw SQL at compile time. There's no runtime reflection, no query builder overhead, and no ORM magic. I write the exact SQL that runs — including `SELECT ... FOR UPDATE` for pessimistic locking. With GORM, I'd need to use `Clauses(clause.Locking{...})` which is less transparent and harder to optimize.

**Follow-up: How does sqlc handle transactions?**

> The generated `Queries` struct has a `WithTx(tx *sql.Tx)` method that returns a new `Queries` scoped to the transaction. Both `*sql.DB` and `*sql.Tx` implement the `DBTX` interface, so the same generated functions work in both contexts.

---

### Go-Specific Questions

**Q4: Why `defer tx.Rollback()`?**

> It's a safety net. If the function returns early due to an error (before `tx.Commit()`), the deferred Rollback cleans up the transaction. If Commit succeeds, calling Rollback afterward is a no-op — `database/sql` returns `sql.ErrTxDone` which is safely ignored. This pattern ensures no transaction is ever left open.

**Follow-up: What happens if both Commit and Rollback fail?**

> If Commit fails, the transaction is automatically rolled back by PostgreSQL. The deferred Rollback returns `sql.ErrTxDone`. If the database connection is lost, both fail, but PostgreSQL's WAL ensures uncommitted transactions are rolled back on recovery.

---

**Q5: How do you handle graceful shutdown?**

> I use `signal.Notify` to listen for SIGINT and SIGTERM. When received, I cancel the context (stopping the expiry worker) and call `srv.Shutdown()` with a 10-second timeout. This drains in-flight requests before the server exits. The `defer tx.Rollback()` in the booking service ensures no transaction is left in a partial state.

---

**Q6: Explain the concurrency test.**

> I spawn 100 goroutines, each with a unique user ID, all calling `LockSeat()` on the same seat simultaneously. I use `sync.WaitGroup` to wait for all goroutines to finish, and `atomic.AddInt64` to safely count successes. The test asserts that exactly 1 goroutine succeeded. The `-race` flag detects any data races. The test passes in ~0.2 seconds, proving the locking mechanism works under contention.

---

### Database Questions

**Q7: What isolation level are you using?**

> Read Committed, PostgreSQL's default. Each statement sees a snapshot as of the start of that statement. `SELECT ... FOR UPDATE` upgrades to an exclusive row lock, preventing other transactions from modifying the row until the transaction ends.

**Follow-up: Would Serializable isolation be better?**

> Serializable would prevent phantom reads and write skew, but it's overkill here. We're only modifying one row at a time, and `FOR UPDATE` already provides the serialization we need. Serializable adds overhead (predicate locks, serialization failures) without benefit for this access pattern.

---

**Q8: Why UUIDs over auto-increment integers?**

> UUIDs prevent enumeration attacks (can't guess `seat_id=5`), work in distributed systems (no central sequence), and allow client-side ID generation. The tradeoff is larger index size (16 bytes vs 4 bytes) and slower sequential inserts (random I/O vs sequential I/O). For a booking system with ~100K seats, the index size difference is negligible.

**Follow-up: UUIDs cause index fragmentation. How do you handle that?**

> For the seats table, fragmentation isn't a concern because seats are bulk-inserted once per show and then only updated (not inserted). For the reservations table, which grows continuously, I could use `uuidv7` (time-sortable UUIDs) to reduce fragmentation, or add `pg_repack` as a maintenance job.

---

### Redis Questions

**Q9: What happens if the Redis SetEx fails after a successful Postgres commit?**

> The lock exists in Postgres but has no TTL in Redis. The seat stays locked until the user confirms, releases, or a fallback polling job detects the stale lock. I log the error for investigation. This is acceptable because Postgres is the source of truth — the system is still correct, just without auto-expiry for that specific lock.

**Follow-up: How would you make this more resilient?**

> I'd implement the outbox pattern: write a "pending TTL" record to a Postgres table within the same transaction as the lock. A separate worker reads this table and sets the Redis key. If Redis is down, the worker retries. This guarantees eventual consistency between Postgres and Redis.

---

**Q10: Explain Redis keyspace notifications.**

> Redis can publish events when keys change. The `__keyevent@0__:expired` channel fires when a key expires. I configure this with `CONFIG SET notify-keyspace-events Ex`. The `E` enables keyevent events, `x` limits to expiry events only. The Go worker subscribes to this channel using `redis.Subscribe()` and processes each expired key.

**Follow-up: Are keyspace notifications reliable?**

> No. They're fire-and-forget. If no one is listening when the event fires, it's lost. Redis doesn't queue or retry. This is why Postgres is the source of truth — even if the notification is missed, the lock exists in Postgres and can be cleaned up by a fallback mechanism.

---

### Security Questions

**Q11: How do you store passwords?**

> bcrypt with the default cost factor (10). bcrypt automatically generates a random salt and embeds it in the hash. The cost factor makes brute-force attacks computationally expensive — each hash takes ~100ms, so testing 10 billion passwords would take ~30 years on a single CPU.

**Follow-up: Why bcrypt over Argon2?**

> Argon2 is technically superior (memory-hard, resistant to GPU attacks), but bcrypt is well-tested, widely supported, and sufficient for this use case. The default cost factor can be increased over time as hardware improves.

---

**Q12: How do you prevent JWT tampering?**

> The JWT is signed with HMAC-SHA256 using a server-side secret. The `ValidateToken` function explicitly checks that the signing method is HMAC (preventing algorithm confusion attacks). If the payload is modified, the signature won't match and the token is rejected.

**Follow-up: What if the JWT secret is leaked?**

> All issued tokens become forgeable. Mitigation: (1) Use a strong, randomly generated secret, (2) Rotate secrets periodically, (3) Use short token expiry (24 hours), (4) Implement token revocation via a Redis blacklist for compromised tokens.

---

### Production Questions

**Q13: How would you scale this to 1 million concurrent users?**

> **Database**: Add read replicas for seat map queries. The write path (lock/confirm) must go to the primary, but reads (list seats, get event) can go to replicas. Connection pooling with PgBouncer to handle many concurrent connections.
>
> **Application**: Run multiple Go instances behind a load balancer. Go's goroutine model handles thousands of concurrent connections per instance with minimal memory.
>
> **Redis**: Redis Cluster for horizontal scaling. The keyspace notifications would need to be handled per-shard.
>
> **Bottleneck**: The per-seat row lock is the fundamental bottleneck. For extremely popular seats, I could implement a virtual waiting room (queue) that throttles requests before they reach the database.

---

**Q14: How do you monitor this system in production?**

> **Metrics**: Lock acquisition latency (p50, p95, p99), lock contention rate (how often `FOR UPDATE` blocks), Redis TTL set failures, expiry worker processing time, active locks count.
>
> **Alerts**: Redis connection failures, Postgres connection pool exhaustion, locks stuck for > 10 minutes (double the TTL), high contention rate.
>
> **Logging**: Structured JSON logs with zap. Every lock/unlock/confirm operation is logged with seat_id, user_id, and duration.

---

**Q15: What would you add if you had more time?**

> 1. **Rate limiting**: Per-user rate limit on lock attempts (e.g., 10/minute) to prevent abuse
> 2. **Outbox pattern**: For reliable Redis TTL setting within the Postgres transaction
> 3. **Distributed tracing**: OpenTelemetry to trace a request across Go → Postgres → Redis
> 4. **CQRS**: Separate read model (seat map) from write model (lock/confirm) for better scalability
> 5. **Idempotency keys**: Prevent duplicate booking requests from double-charging
> 6. **WebSocket notifications**: Real-time seat map updates for all connected clients

---

## 16. GitHub Repo Showcase Guide

### Repository Structure

Your repo should look clean and professional. Here's the exact structure:

```
bms-flash-sale-engine/
├── cmd/
│   ├── api/
│   │   └── main.go
│   └── migrate/
│       └── main.go
├── internal/
│   ├── config/
│   │   └── config.go
│   ├── db/
│   │   ├── postgres.go
│   │   └── redis.go
│   ├── handlers/
│   │   ├── auth_handler.go
│   │   ├── booking_handler.go
│   │   ├── event_handler.go
│   │   ├── helpers.go
│   │   └── seat_handler.go
│   ├── middleware/
│   │   └── auth.go
│   ├── queries/          ← sqlc-generated (add a note)
│   │   ├── db.go
│   │   ├── models.go
│   │   ├── events.sql.go
│   │   ├── reservations.sql.go
│   │   ├── seats.sql.go
│   │   ├── shows.sql.go
│   │   └── users.sql.go
│   ├── services/
│   │   ├── auth_service.go
│   │   ├── booking_service.go
│   │   └── booking_service_test.go
│   └── worker/
│       └── expiry_worker.go
├── migrations/
│   ├── 000001_init.up.sql
│   └── 000001_init.down.sql
├── sqlc/
│   └── queries/
│       ├── events.sql
│       ├── reservations.sql
│       ├── seats.sql
│       ├── shows.sql
│       └── users.sql
├── .env.example
├── .gitignore
├── docker-compose.yml
├── explaination.md
├── go.mod
├── go.sum
├── Makefile
├── README.md
└── demo.sh
```

### README.md — What to Include

Your README is the first thing recruiters and engineering managers see. Structure it as:

```markdown
# BMS Flash-Sale Engine

A high-concurrency ticket booking API that guarantees zero double-bookings
using PostgreSQL pessimistic locking and Redis TTL-based expiry.

## The Problem It Solves
When thousands of users try to book the same seat simultaneously,
this system ensures exactly one succeeds — no double-bookings, ever.

## Key Technical Highlights
- **Pessimistic Locking**: `SELECT ... FOR UPDATE` forces concurrent
  transactions to queue at the database level
- **Redis Keyspace Notifications**: Event-driven 5-minute lock expiry
  (no polling, no cron jobs)
- **sqlc over ORM**: Raw SQL with compile-time type safety — zero
  runtime overhead
- **ACID Transactions**: Every state change is atomic with proper
  rollback handling
- **Proven Under Load**: 100 concurrent goroutines, exactly 1 succeeds

## Tech Stack
Go · PostgreSQL · Redis · sqlc · Chi · JWT · Docker

## Quick Start
(docker compose up, migrate, run — 3 commands)

## API Endpoints
(table of endpoints with descriptions)

## Architecture Diagram
(ASCII diagram showing the flow)

## Testing
(go test -race results)
```

### Commit History — Tell a Story

Don't push everything in one commit. Structure your commits to show your thought process:

```
1. feat: initial project structure and Go module setup
2. feat: add Docker Compose for PostgreSQL and Redis
3. feat: add database migrations and sqlc configuration
4. feat: implement user authentication with JWT
5. feat: implement event and show CRUD endpoints
6. feat: implement seat auto-generation in grid layout
7. feat: implement core booking engine with pessimistic locking
8. feat: add Redis TTL integration for lock expiry
9. feat: implement Redis keyspace notification expiry worker
10. test: add concurrency tests proving zero double-bookings
11. docs: add comprehensive README and architecture documentation
```

### Branch Strategy

```
main              ← Clean, working code
├── feature/auth  ← Authentication implementation
├── feature/booking ← Booking engine
├── feature/expiry  ← Expiry worker
└── test/concurrency ← Concurrency tests
```

### Pin a Comment on Your LinkedIn/Resume Post

When sharing this project, pin a comment with:

```
Technical decisions I'm proud of:

1. SELECT ... FOR UPDATE instead of optimistic locking
   → Deterministic results under contention, no retry storms

2. Redis keyspace notifications instead of polling
   → Millisecond-precision expiry with zero DB overhead

3. sqlc instead of GORM
   → Full control over SQL, compile-time type safety

4. Postgres as source of truth, Redis as optimization layer
   → System remains correct even if Redis goes down

5. defer tx.Rollback() as safety net
   → No transaction is ever left open, even on panics
```

### What to Highlight in Interviews

When this project comes up in an interview, steer the conversation toward:

1. **"I chose pessimistic locking because..."** — Shows you understand tradeoffs between optimistic and pessimistic concurrency control
2. **"Postgres is the source of truth, Redis is an optimization"** — Shows you understand system design principles (don't rely on cache for correctness)
3. **"I wrote raw SQL with sqlc instead of an ORM"** — Shows you understand what happens at the database level
4. **"I tested with 100 concurrent goroutines"** — Shows you think about correctness under contention
5. **"The expiry worker is event-driven, not polling"** — Shows you understand efficient system design
6. **"I handle graceful shutdown with signal handling"** — Shows production-readiness thinking

### README Badges to Add

```markdown
![Go](https://img.shields.io/badge/Go-1.26-00ADD8?style=flat&logo=go)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-15-336791?style=flat&logo=postgresql)
![Redis](https://img.shields.io/badge/Redis-7-DC382D?style=flat&logo=redis)
![License](https://img.shields.io/badge/License-MIT-green)
```

### .gitignore — Don't Commit These

```
bin/
.env
*.exe
vendor/
.DS_Store
postgres_data/
redis_data/
```

### Final Checklist Before Publishing

- [ ] All tests pass with `go test -race ./...`
- [ ] `go vet ./...` reports no issues
- [ ] `.env` is in `.gitignore` (never commit secrets)
- [ ] `.env.example` has placeholder values
- [ ] `docker compose up -d` works from a clean clone
- [ ] `make migrate-up && make run` starts the server
- [ ] `./demo.sh` demonstrates the full flow
- [ ] README has setup instructions, architecture diagram, and API docs
- [ ] Commit history tells a logical story
- [ ] No hardcoded secrets anywhere in the code
