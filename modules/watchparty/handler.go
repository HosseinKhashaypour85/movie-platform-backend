package watchparty

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

type Handler struct {
	service *Service
	logger  *slog.Logger
}

func NewHandler(s *Service, logger *slog.Logger) *Handler {
	return &Handler{service: s, logger: logger}
}

func (h *Handler) CreateRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	var req CreateRoomRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		httpx.Error(w, 400, "invalid_json", "request must contain one JSON object")
		return
	}

	room, err := h.service.CreateRoom(r.Context(), userID, req)
	if err != nil {
		h.handleError(w, err)
		return
	}
	httpx.JSON(w, 201, room.ToResponse())
}

func (h *Handler) JoinRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	var req JoinRoomRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		httpx.Error(w, 400, "invalid_json", "request must contain one JSON object")
		return
	}

	room, err := h.service.JoinRoom(r.Context(), userID, req.InviteCode)
	if err != nil {
		h.handleError(w, err)
		return
	}
	httpx.JSON(w, 200, room.ToResponse())
}

func (h *Handler) GetRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	room, err := h.service.GetRoom(r.Context(), roomID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "room not found")
			return
		}
		h.handleError(w, err)
		return
	}

	_, err = h.service.repo.FindMember(r.Context(), roomID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 403, "forbidden", "not a member of this room")
			return
		}
		h.handleError(w, err)
		return
	}

	resp := room.ToResponse()
	if room.State != nil {
		resp.State = &StateResponse{
			IsPlaying:       room.State.IsPlaying,
			PositionSeconds: room.State.PositionSeconds,
			PlaybackRate:    room.State.PlaybackRate,
			UpdatedAt:       room.State.UpdatedAt,
			UpdatedBy:       room.State.UpdatedBy,
		}
	}
	httpx.JSON(w, 200, resp)
}

func (h *Handler) GetRoomMembers(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	_, err := h.service.repo.FindMember(r.Context(), roomID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 403, "forbidden", "not a member of this room")
			return
		}
		h.handleError(w, err)
		return
	}

	members, err := h.service.GetRoomMembers(r.Context(), roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	resp := make([]MemberResponse, len(members))
	for i, m := range members {
		resp[i] = m.ToResponse()
	}
	httpx.JSON(w, 200, map[string]any{"items": resp})
}

func (h *Handler) LeaveRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	err := h.service.LeaveRoom(r.Context(), userID, roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) InviteMembers(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	hostMember, err := h.service.repo.FindMember(r.Context(), roomID, userID)
	if err != nil || hostMember.Role != MemberRoleHost {
		httpx.Error(w, 403, "forbidden", "only the host can invite members")
		return
	}

	var req InviteRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		httpx.Error(w, 400, "invalid_json", "request must contain one JSON object")
		return
	}

	room, err := h.service.GetRoom(r.Context(), roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	count, err := h.service.repo.CountMembers(r.Context(), roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	available := int(room.MaxMembers) - int(count)
	if available <= 0 {
		httpx.Error(w, 400, "room_full", "room has reached maximum capacity")
		return
	}

	if len(req.UserIDs) > available {
		req.UserIDs = req.UserIDs[:available]
	}

	now := time.Now().UTC()
	added := 0
	for _, targetID := range req.UserIDs {
		_, err := h.service.repo.FindMember(r.Context(), roomID, targetID)
		if err == nil {
			continue
		}
		member := &WatchRoomMember{
			RoomID:     roomID,
			UserID:     targetID,
			Role:       MemberRoleMember,
			JoinedAt:   now,
			LastSeenAt: now,
		}
		if err := h.service.repo.AddMember(r.Context(), member); err == nil {
			added++
			h.service.broadcastMemberJoined(r.Context(), room, member)
		}
	}

	httpx.JSON(w, 200, map[string]any{"invited": added})
}

func (h *Handler) KickMember(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	targetID, err := strconv.ParseUint(chi.URLParam(r, "userID"), 10, 64)
	if err != nil || targetID == 0 {
		httpx.Error(w, 400, "invalid_user_id", "invalid user id")
		return
	}

	err = h.service.KickMember(r.Context(), userID, uint(targetID), roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) TransferHost(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	var req TransferHostRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		httpx.Error(w, 400, "invalid_json", "request must contain one JSON object")
		return
	}

	err := h.service.TransferHost(r.Context(), userID, req.UserID, roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) CloseRoom(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}

	roomID := chi.URLParam(r, "id")
	if roomID == "" {
		httpx.Error(w, 400, "invalid_id", "room id is required")
		return
	}

	err := h.service.CloseRoom(r.Context(), userID, roomID)
	if err != nil {
		h.handleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleError(w http.ResponseWriter, err error) {
	var wpErr *watchPartyError
	if errors.As(err, &wpErr) {
		status := 400
		switch wpErr.Code() {
		case "room_closed", "room_expired":
			status = 409
		case "room_full":
			status = 409
		case "already_member":
			status = 409
		case "not_member":
			status = 403
		case "not_host":
			status = 403
		case "invalid_invite_code":
			status = 404
		case "asset_not_found":
			status = 404
		case "host_busy":
			status = 409
		}
		httpx.Error(w, status, wpErr.Code(), wpErr.message)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		httpx.Error(w, 404, "not_found", "resource not found")
		return
	}
	h.logger.Error("watch party error", "error", err)
	httpx.Error(w, 500, "internal_error", "internal server error")
}