-- name: CreateShow :one
INSERT INTO shows (event_id, start_time, end_time)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetShow :one
SELECT * FROM shows WHERE id = $1;

-- name: ListShowsByEvent :many
SELECT * FROM shows WHERE event_id = $1 ORDER BY start_time ASC;

-- name: DeleteShow :exec
DELETE FROM shows WHERE id = $1;
