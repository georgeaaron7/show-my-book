-- name: CreateEvent :one
INSERT INTO events (title, description, venue)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetEvent :one
SELECT * FROM events WHERE id = $1;

-- name: ListEvents :many
SELECT * FROM events ORDER BY created_at DESC;

-- name: DeleteEvent :exec
DELETE FROM events WHERE id = $1;
