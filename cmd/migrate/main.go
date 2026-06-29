package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
)

func main() {
	action := flag.String("action", "up", "migration action: up, down, redo")
	flag.Parse()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://bms_user:bms_password@localhost:5433/bms_db?sslmode=disable"
	}

	m, err := migrate.New("file://migrations", dsn)
	if err != nil {
		log.Fatalf("create migrate instance: %v", err)
	}

	switch *action {
	case "up":
		if err := m.Up(); err != nil && err != migrate.ErrNoChange {
			log.Fatalf("migrate up: %v", err)
		}
		fmt.Println("migrations applied successfully")
	case "down":
		if err := m.Down(); err != nil && err != migrate.ErrNoChange {
			log.Fatalf("migrate down: %v", err)
		}
		fmt.Println("migrations rolled back successfully")
	case "redo":
		if err := m.Down(); err != nil && err != migrate.ErrNoChange {
			log.Fatalf("migrate redo (down): %v", err)
		}
		m2, err := migrate.New("file://migrations", dsn)
		if err != nil {
			log.Fatalf("create migrate instance: %v", err)
		}
		if err := m2.Up(); err != nil && err != migrate.ErrNoChange {
			log.Fatalf("migrate redo (up): %v", err)
		}
		fmt.Println("migrations redone successfully")
	default:
		log.Fatalf("unknown action: %s", *action)
	}
}
