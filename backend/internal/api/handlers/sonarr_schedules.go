package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/artyomsv/marauder/backend/internal/crypto"
	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/artyomsv/marauder/backend/internal/problem"
	"github.com/artyomsv/marauder/backend/internal/sonarr"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type sonarrSchedulesReader interface {
	ListByUser(ctx context.Context, id uuid.UUID) ([]repo.SonarrSchedule, error)
	Bind(ctx context.Context, topicID, instanceID uuid.UUID, seriesID, season, episode int) error
	BindManual(ctx context.Context, topicID, instanceID uuid.UUID, seriesID, season int) error
	Unbind(ctx context.Context, topicID, userID uuid.UUID) error
}

type sonarrLinkInstances interface {
	List(ctx context.Context, master *crypto.MasterKey) ([]domain.SonarrInstance, error)
	Get(ctx context.Context, master *crypto.MasterKey, id uuid.UUID) (*domain.SonarrInstance, error)
}

type sonarrLinkTopics interface {
	GetByID(ctx context.Context, id uuid.UUID, userID *uuid.UUID) (*domain.Topic, error)
}

type SonarrSchedules struct {
	Store     sonarrSchedulesReader
	Instances sonarrLinkInstances
	Topics    sonarrLinkTopics
	Clients   clientsLookup
	Master    *crypto.MasterKey
	BaseURL   string
}

func (h *SonarrSchedules) visibleInstance(ctx context.Context, userID, id uuid.UUID) (*domain.SonarrInstance, error) {
	inst, err := h.Instances.Get(ctx, h.Master, id)
	if err != nil {
		return nil, err
	}
	if !inst.Enabled || inst.OwnerUserID == nil || *inst.OwnerUserID != userID {
		return nil, repo.ErrNotFound
	}
	return inst, nil
}

// Instances exposes names only, never decrypted API keys or instance defaults.
func (h *SonarrSchedules) InstancesList(w http.ResponseWriter, r *http.Request) {
	uid, perr := currentUserID(r)
	if perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	instances, err := h.Instances.List(r.Context(), h.Master)
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrInternal(err.Error()))
		return
	}
	views := make([]map[string]string, 0)
	for _, inst := range instances {
		if inst.Enabled && inst.OwnerUserID != nil && *inst.OwnerUserID == uid {
			views = append(views, map[string]string{"id": inst.ID.String(), "name": inst.Name})
		}
	}
	writeJSON(w, http.StatusOK, views)
}

func (h *SonarrSchedules) Series(w http.ResponseWriter, r *http.Request) {
	uid, perr := currentUserID(r)
	if perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "instanceID"))
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrBadRequest("invalid instance id"))
		return
	}
	inst, err := h.visibleInstance(r.Context(), uid, id)
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrNotFound("Sonarr instance not found"))
		return
	}
	series, err := sonarr.NewClient(inst.URL, inst.APIKey, 10*time.Second).Series(r.Context())
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrInternal("Sonarr library is unavailable"))
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := make([]sonarr.Series, 0)
	for _, item := range series {
		if q == "" || strings.Contains(strings.ToLower(item.Title), q) {
			out = append(out, item)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type linkRequest struct {
	InstanceID   uuid.UUID `json:"instance_id"`
	SeriesID     int       `json:"series_id"`
	SeasonNumber int       `json:"season_number"`
}

func (h *SonarrSchedules) Bind(w http.ResponseWriter, r *http.Request) {
	uid, perr := currentUserID(r)
	if perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	topicID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrBadRequest("invalid topic id"))
		return
	}
	topic, err := h.Topics.GetByID(r.Context(), topicID, &uid)
	if err != nil || topic == nil {
		problem.Write(w, r, h.BaseURL, problem.ErrNotFound("topic not found"))
		return
	}
	var req linkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.InstanceID == uuid.Nil || req.SeriesID <= 0 || req.SeasonNumber < 0 {
		problem.Write(w, r, h.BaseURL, problem.ErrBadRequest("invalid Sonarr link"))
		return
	}
	if perr := h.BindTopic(r.Context(), uid, topic, req); perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"topic_id": topicID.String(), "series_id": strconv.Itoa(req.SeriesID)})
}

func (h *SonarrSchedules) BindTopic(ctx context.Context, uid uuid.UUID, topic *domain.Topic, req linkRequest) *problem.Error {
	if !topic.ReplaceOnUpdate || topic.ReplaceDeleteData || topic.NotifyOnly {
		return problem.ErrUnprocessable("Sonarr topics require replacement without deleting data and a download client")
	}
	if perr := h.ValidateClient(ctx, uid, topic.ClientID); perr != nil {
		return perr
	}
	inst, err := h.visibleInstance(ctx, uid, req.InstanceID)
	if err != nil {
		return problem.ErrNotFound("Sonarr instance not found")
	}
	series, err := sonarr.NewClient(inst.URL, inst.APIKey, 10*time.Second).Series(ctx)
	if err != nil {
		return problem.ErrInternal("Sonarr library is unavailable")
	}
	for _, item := range series {
		if item.ID == req.SeriesID {
			for _, season := range item.Seasons {
				if season.SeasonNumber == req.SeasonNumber {
					if err := h.Store.BindManual(ctx, topic.ID, req.InstanceID, req.SeriesID, req.SeasonNumber); err != nil {
						return problem.ErrInternal("save Sonarr link failed")
					}
					return nil
				}
			}
		}
	}
	return problem.ErrUnprocessable("series or season is not in the Sonarr library")
}

func (h *SonarrSchedules) ValidateClient(ctx context.Context, uid uuid.UUID, clientID *uuid.UUID) *problem.Error {
	var client *domain.Client
	var err error
	if clientID != nil {
		client, err = h.Clients.GetByID(ctx, *clientID, uid)
	} else {
		client, err = h.Clients.GetDefault(ctx, uid)
	}
	if err != nil || client == nil || client.ClientName != "qbittorrent" {
		return problem.ErrUnprocessable("Sonarr linked topics require a qBittorrent client")
	}
	return nil
}

func (h *SonarrSchedules) Unbind(w http.ResponseWriter, r *http.Request) {
	uid, perr := currentUserID(r)
	if perr != nil {
		problem.Write(w, r, h.BaseURL, perr)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrBadRequest("invalid topic id"))
		return
	}
	if _, err = h.Topics.GetByID(r.Context(), id, &uid); errors.Is(err, repo.ErrNotFound) {
		problem.Write(w, r, h.BaseURL, problem.ErrNotFound("topic not found"))
		return
	} else if err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrInternal("topic lookup failed"))
		return
	}
	if err := h.Store.Unbind(r.Context(), id, uid); err != nil {
		problem.Write(w, r, h.BaseURL, problem.ErrInternal("remove Sonarr link failed"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
