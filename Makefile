.PHONY: build run migrate-up migrate-down migrate-redo test sqlc-generate docker-up docker-down

build:
	go build -o bin/api ./cmd/api

run: build
	./bin/api

migrate-up:
	go run ./cmd/migrate -action=up

migrate-down:
	go run ./cmd/migrate -action=down

migrate-redo:
	go run ./cmd/migrate -action=redo

test:
	go test -v -race ./...

test-concurrent:
	go test -v -race -run TestConcurrentLockSameSeat ./internal/services/

sqlc-generate:
	$(shell go env GOPATH)/bin/sqlc generate

docker-up:
	docker compose up -d

docker-down:
	docker compose down

docker-logs:
	docker compose logs -f
