-- name: CreateReservation :one
INSERT INTO reservations (user_id, seat_id, show_id, status, locked_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetReservation :one
SELECT * FROM reservations WHERE id = $1;

-- name: GetReservationBySeatAndUser :one
SELECT * FROM reservations WHERE seat_id = $1 AND user_id = $2 AND status = 'pending';

-- name: ConfirmReservation :one
UPDATE reservations
SET status = 'confirmed',
    confirmed_at = NOW()
WHERE id = $1 AND status = 'pending'
RETURNING *;

-- name: ExpireReservation :one
UPDATE reservations
SET status = 'expired'
WHERE seat_id = $1 AND status = 'pending'
RETURNING *;

-- name: CancelReservation :one
UPDATE reservations
SET status = 'cancelled'
WHERE id = $1 AND status = 'pending'
RETURNING *;

-- name: ListReservationsByUser :many
SELECT * FROM reservations WHERE user_id = $1 ORDER BY created_at DESC;

-- name: ListReservationsByShow :many
SELECT * FROM reservations WHERE show_id = $1 ORDER BY created_at DESC;
