package handlers

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/middleware"
	"github.com/aarongeorge/bms-clone/internal/services"
)

type BookingHandler struct {
	bookingService *services.BookingService
	logger         *zap.Logger
}

func NewBookingHandler(bs *services.BookingService, logger *zap.Logger) *BookingHandler {
	return &BookingHandler{bookingService: bs, logger: logger}
}

func (h *BookingHandler) LockSeat(w http.ResponseWriter, r *http.Request) {
	seatID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid seat id"})
		return
	}

	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	result, err := h.bookingService.LockSeat(r.Context(), userID, seatID)
	if err != nil {
		if err == services.ErrSeatNotAvailable {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "seat is not available"})
			return
		}
		h.logger.Error("lock seat failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to lock seat"})
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (h *BookingHandler) ConfirmBooking(w http.ResponseWriter, r *http.Request) {
	seatID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid seat id"})
		return
	}

	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	reservation, err := h.bookingService.ConfirmBooking(r.Context(), userID, seatID)
	if err != nil {
		if err == services.ErrSeatNotLocked {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "seat is not locked by you"})
			return
		}
		if err == services.ErrReservationNotFound {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "reservation not found"})
			return
		}
		h.logger.Error("confirm booking failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to confirm booking"})
		return
	}

	writeJSON(w, http.StatusOK, reservation)
}

func (h *BookingHandler) ReleaseLock(w http.ResponseWriter, r *http.Request) {
	seatID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid seat id"})
		return
	}

	userID, ok := middleware.GetUserID(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	if err := h.bookingService.ReleaseLock(r.Context(), userID, seatID); err != nil {
		if err == services.ErrSeatNotLocked {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "seat is not locked by you"})
			return
		}
		h.logger.Error("release lock failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to release lock"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "lock released"})
}
