package watchparty

import (
	"github.com/go-chi/chi/v5"
)

func RegisterRoutes(r chi.Router, h *Handler) {
	r.Route("/watch-rooms", func(r chi.Router) {
		r.Post("/", h.CreateRoom)
		r.Post("/join", h.JoinRoom)
		r.Get("/{id}", h.GetRoom)
		r.Get("/{id}/members", h.GetRoomMembers)
		r.Post("/{id}/leave", h.LeaveRoom)
		r.Post("/{id}/invite", h.InviteMembers)
		r.Post("/{id}/kick/{userID}", h.KickMember)
		r.Post("/{id}/transfer-host", h.TransferHost)
		r.Delete("/{id}", h.CloseRoom)
	})
}

func RegisterWebSocketRoute(r chi.Router, hub *WSHub) {
	r.Route("/watch-rooms", func(r chi.Router) {
		r.Get("/{id}/ws", hub.HandleWebSocket)
	})
}
