package config

import (
	"os"
	"strconv"
	"time"
)

type Config struct {
	DatabaseURL       string
	RedisURL          string
	JWTSecret         string
	ServerPort        string
	LockDuration      time.Duration
}

func Load() *Config {
	lockMinutes := 5
	if v := os.Getenv("LOCK_DURATION_MINUTES"); v != "" {
		if m, err := strconv.Atoi(v); err == nil {
			lockMinutes = m
		}
	}

	port := "8080"
	if v := os.Getenv("SERVER_PORT"); v != "" {
		port = v
	}

	return &Config{
		DatabaseURL:  getEnv("DATABASE_URL", "postgres://bms_user:bms_password@localhost:5432/bms_db?sslmode=disable"),
		RedisURL:     getEnv("REDIS_URL", "localhost:6379"),
		JWTSecret:    getEnv("JWT_SECRET", "dev-secret-key"),
		ServerPort:   port,
		LockDuration: time.Duration(lockMinutes) * time.Minute,
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
