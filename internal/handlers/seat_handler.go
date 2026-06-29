package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"

	"database/sql"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aarongeorge/bms-clone/internal/queries"
)

type SeatHandler struct {
	queries *queries.Queries
	logger  *zap.Logger
}

func NewSeatHandler(q *queries.Queries, logger *zap.Logger) *SeatHandler {
	return &SeatHandler{queries: q, logger: logger}
}

type createSeatsRequest struct {
	Rows  int `json:"rows"`
	Cols  int `json:"cols"`
}

func (h *SeatHandler) CreateSeatsForShow(w http.ResponseWriter, r *http.Request) {
	showID, err := uuid.Parse(chi.URLParam(r, "showID"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid show id"})
		return
	}

	var req createSeatsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if req.Rows <= 0 || req.Cols <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "rows and cols must be positive"})
		return
	}

	if req.Rows > 26 || req.Cols > 50 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "maximum 26 rows (A-Z) and 50 columns"})
		return
	}

	_, err = h.queries.GetShow(r.Context(), showID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "show not found"})
		return
	}

	var created []queries.Seat
	for row := 0; row < req.Rows; row++ {
		rowLabel := string(rune('A' + row))
		for col := 1; col <= req.Cols; col++ {
			seatLabel := fmt.Sprintf("%s%d", rowLabel, col)
			seat, err := h.queries.CreateSeat(r.Context(), queries.CreateSeatParams{
				ShowID:    showID,
				SeatLabel: seatLabel,
			})
			if err != nil {
				h.logger.Error("create seat failed", zap.String("seat_label", seatLabel), zap.Error(err))
				continue
			}
			created = append(created, seat)
		}
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"message":    fmt.Sprintf("created %d seats", len(created)),
		"seats":      created,
		"total":      len(created),
	})
}

func (h *SeatHandler) ListSeatsByShow(w http.ResponseWriter, r *http.Request) {
	showID, err := uuid.Parse(chi.URLParam(r, "showID"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid show id"})
		return
	}

	seats, err := h.queries.ListSeatsByShow(r.Context(), showID)
	if err != nil {
		h.logger.Error("list seats failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}

	writeJSON(w, http.StatusOK, seats)
}

func (h *SeatHandler) GetSeat(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid seat id"})
		return
	}

	seat, err := h.queries.GetSeat(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "seat not found"})
		return
	}

	writeJSON(w, http.StatusOK, seat)
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{Valid: false}
	}
	return sql.NullString{String: s, Valid: true}
}
