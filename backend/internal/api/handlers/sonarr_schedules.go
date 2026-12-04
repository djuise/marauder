package handlers

import (
	"context"
	"net/http"

	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/problem"
	"github.com/google/uuid"
)

type sonarrSchedulesReader interface {
	ListByUser(ctx context.Context, id uuid.UUID) ([]repo.SonarrSchedule, error)
}

type SonarrSchedules struct {
	Store   sonarrSchedulesReader
	BaseURL string
}

func (h *SonarrSchedules) List(w http.ResponseWriter, r *http.Request) {
	userID, perr := currentUserID(r)
	if perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusOK, []repo.SonarrSchedule{})
		return
	}
	schedules, err := h.Store.ListByUser(r.Context(), userID)
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrInternal(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, schedules)
}
