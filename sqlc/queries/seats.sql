-- name: CreateSeat :one
INSERT INTO seats (show_id, seat_label)
VALUES ($1, $2)
RETURNING *;

-- name: GetSeat :one
SELECT * FROM seats WHERE id = $1;

-- name: GetSeatForUpdate :one
SELECT * FROM seats WHERE id = $1 FOR UPDATE;

-- name: ListSeatsByShow :many
SELECT * FROM seats WHERE show_id = $1 ORDER BY seat_label ASC;

-- name: LockSeat :one
UPDATE seats
SET status = 'locked',
    locked_by = $2,
    locked_at = $3
WHERE id = $1 AND status = 'available'
RETURNING *;

-- name: ConfirmSeat :one
UPDATE seats
SET status = 'booked',
    locked_by = NULL,
    locked_at = NULL
WHERE id = $1 AND locked_by = $2
RETURNING *;

-- name: ReleaseLock :one
UPDATE seats
SET status = 'available',
    locked_by = NULL,
    locked_at = NULL
WHERE id = $1 AND locked_by = $2 AND status = 'locked'
RETURNING *;

-- name: ReleaseLockBySeat :one
UPDATE seats
SET status = 'available',
    locked_by = NULL,
    locked_at = NULL
WHERE id = $1 AND status = 'locked'
RETURNING *;
