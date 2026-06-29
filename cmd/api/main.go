package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/joho/godotenv"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/config"
	"github.com/aarongeorge/bms-clone/internal/db"
	"github.com/aarongeorge/bms-clone/internal/handlers"
	appmiddleware "github.com/aarongeorge/bms-clone/internal/middleware"
	"github.com/aarongeorge/bms-clone/internal/queries"
	"github.com/aarongeorge/bms-clone/internal/services"
	"github.com/aarongeorge/bms-clone/internal/worker"
)

func main() {
	godotenv.Load()

	logger, _ := zap.NewProduction()
	defer logger.Sync()

	cfg := config.Load()

	pgDB, err := db.NewPostgresDB(cfg.DatabaseURL)
	if err != nil {
		logger.Fatal("failed to connect to postgres", zap.Error(err))
	}
	defer pgDB.Close()
	logger.Info("connected to postgres")

	rdb, err := db.NewRedisClient(cfg.RedisURL)
	if err != nil {
		logger.Fatal("failed to connect to redis", zap.Error(err))
	}
	defer rdb.Close()
	logger.Info("connected to redis")

	q := queries.New(pgDB)

	authService := services.NewAuthService(q, cfg.JWTSecret)
	bookingService := services.NewBookingService(pgDB, q, rdb, logger, cfg.LockDuration)

	authHandler := handlers.NewAuthHandler(authService, logger)
	eventHandler := handlers.NewEventHandler(q, logger)
	seatHandler := handlers.NewSeatHandler(q, logger)
	bookingHandler := handlers.NewBookingHandler(bookingService, logger)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/register", authHandler.Register)
		r.Post("/login", authHandler.Login)

		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.JWTAuth(authService))

			r.Route("/events", func(r chi.Router) {
				r.Post("/", eventHandler.CreateEvent)
				r.Get("/", eventHandler.ListEvents)
				r.Get("/{id}", eventHandler.GetEvent)
				r.Delete("/{id}", eventHandler.DeleteEvent)
			})

			r.Route("/shows", func(r chi.Router) {
				r.Post("/", eventHandler.CreateShow)
				r.Get("/{id}", eventHandler.GetShow)
				r.Get("/event/{eventID}", eventHandler.ListShowsByEvent)

				r.Route("/{showID}/seats", func(r chi.Router) {
					r.Post("/", seatHandler.CreateSeatsForShow)
					r.Get("/", seatHandler.ListSeatsByShow)
				})
			})

			r.Route("/seats/{id}", func(r chi.Router) {
				r.Get("/", seatHandler.GetSeat)
				r.Post("/lock", bookingHandler.LockSeat)
				r.Post("/confirm", bookingHandler.ConfirmBooking)
				r.Post("/release", bookingHandler.ReleaseLock)
			})
		})
	})

	expiryWorker := worker.NewExpiryWorker(rdb, bookingService, logger)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go expiryWorker.Start(ctx)

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%s", cfg.ServerPort),
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		logger.Info("server starting", zap.String("port", cfg.ServerPort))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("server failed", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("shutting down server...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Fatal("server forced to shutdown", zap.Error(err))
	}

	logger.Info("server stopped")
}
