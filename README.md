# Show My Book

A Go API for trying out seat reservations under flash-sale traffic. Two requests can ask for the same seat at the same time, but PostgreSQL locks the seat row while the API decides who gets it. A hold lasts five minutes by default. If it isn't confirmed, a worker listens for the Redis expiry event and releases it.

## Run it locally

You'll need Go 1.25 or newer and Docker Compose.

```sh
cp .env.example .env
docker compose up -d --wait
make migrate-up
make run
```

The API listens on port 8080. Compose exposes PostgreSQL on 5433 and Redis on 6379.

With the API running, use `bash demo.sh` (requires `curl` and `jq`) to register, create an event and show, and book a seat. The script uses a fixed demo email, so use a fresh database or change that email before running it again.

## API

Register or log in with `POST /api/v1/register` or `POST /api/v1/login` using an email and password. Send the returned token as `Authorization: Bearer <token>` with the other API calls.

| Action | Request |
| --- | --- |
| Create an event | `POST /api/v1/events` |
| Add a show | `POST /api/v1/shows` |
| Create or list seats | `POST` or `GET /api/v1/shows/{showID}/seats` |
| Hold a seat | `POST /api/v1/seats/{id}/lock` |
| Confirm the hold | `POST /api/v1/seats/{id}/confirm` |
| Give up the hold | `POST /api/v1/seats/{id}/release` |

## Tests

With PostgreSQL and Redis running and migrations applied, run:

```sh
DATABASE_URL='postgres://bms_user:bms_password@localhost:5433/bms_db?sslmode=disable' make test
```

The concurrency test starts 100 attempts for the same seat and checks that exactly one gets the hold. Use `make test-concurrent` with the same database URL to run just that case.

See [the implementation notes](explaination.md) for more on locking and expiry.
