package watchparty

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

// LiveRoom represents an in-memory real-time Watch Party room supporting
// any Gate Play movie/series, synchronized playback, live chat, reactions,
// and WebRTC Mesh signaling for live microphone & webcam streams.
type RoomPermissions struct {
	AllowChat       bool `json:"allow_chat"`
	AllowMic        bool `json:"allow_mic"`
	AllowCam        bool `json:"allow_cam"`
	AllowPlayerCtrl bool `json:"allow_player_ctrl"`
	AllowReactions  bool `json:"allow_reactions"`
	Locked          bool `json:"locked"`
}

func defaultRoomPermissions() RoomPermissions {
	return RoomPermissions{
		AllowChat:       true,
		AllowMic:        true,
		AllowCam:        true,
		AllowPlayerCtrl: false,
		AllowReactions:  true,
		Locked:          false,
	}
}

type LiveRoom struct {
	Code        string          `json:"code"`
	MediaID     string          `json:"media_id,omitempty"`
	Title       string          `json:"title"`
	PosterURL   string          `json:"poster_url,omitempty"`
	StreamURL   string          `json:"stream_url"`
	HostName    string          `json:"host_name"`
	IsPublic    bool            `json:"is_public"`
	IsClosed    bool            `json:"is_closed"`
	Permissions RoomPermissions `json:"permissions"`
	CreatedAt   time.Time       `json:"created_at"`

	mu          sync.RWMutex
	Playing     bool                  `json:"playing"`
	Position    float64               `json:"position"`
	Rate        float64               `json:"rate"`
	UpdatedAt   time.Time             `json:"updated_at"`
	peers       map[string]*livePeer
	chatHistory []liveChatMsg
}

type livePeer struct {
	ID        string
	Name      string
	IsHost    bool
	MicOn     bool
	CamOn     bool
	ChatMuted bool
	conn      *websocket.Conn
	sendCh    chan []byte
	closeMu   sync.Mutex
	closed    bool
}

type livePeerInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsHost    bool   `json:"is_host"`
	MicOn     bool   `json:"mic_on"`
	CamOn     bool   `json:"cam_on"`
	ChatMuted bool   `json:"chat_muted"`
}

type liveChatMsg struct {
	ID        string    `json:"id"`
	PeerID    string    `json:"peer_id"`
	Name      string    `json:"name"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type LiveHub struct {
	mu           sync.RWMutex
	rooms        map[string]*LiveRoom
	roomsEnabled bool
	upgrader     websocket.Upgrader
}

func NewLiveHub() *LiveHub {
	return &LiveHub{
		rooms:        make(map[string]*LiveRoom),
		roomsEnabled: true,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				return true
			},
		},
	}
}

func RegisterLiveRoutes(r chi.Router, h *LiveHub) {
	r.Post("/watch-party/live/rooms", h.CreateRoom)
	r.Get("/watch-party/live/rooms", h.ListRooms)
	r.Get("/watch-party/live/rooms/{code}", h.GetRoom)
	r.Get("/watch-party/live/rooms/{code}/ws", h.ServeWS)
}

func RegisterAdminLiveRoutes(r chi.Router, h *LiveHub) {
	r.Group(func(admin chi.Router) {
		admin.Use(middleware.RequireRole("admin", "super_admin"))
		admin.Get("/admin/watch-party/rooms", h.AdminListRooms)
		admin.Post("/admin/watch-party/rooms", h.AdminCreateRoom)
		admin.Patch("/admin/watch-party/status", h.AdminToggleGlobalStatus)
		admin.Patch("/admin/watch-party/rooms/{code}", h.AdminSetRoomClosed)
		admin.Delete("/admin/watch-party/rooms/{code}", h.AdminDeleteRoom)
	})
}

func generateRoomCode() string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 6)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[n.Int64()]
	}
	return string(b)
}

func (r *LiveRoom) effectivePosition() float64 {
	pos := r.Position
	if r.Playing && !r.UpdatedAt.IsZero() {
		rate := r.Rate
		if rate <= 0 {
			rate = 1
		}
		pos += time.Since(r.UpdatedAt).Seconds() * rate
	}
	if pos < 0 {
		pos = 0
	}
	return pos
}

func (r *LiveRoom) peerListLocked() []livePeerInfo {
	out := make([]livePeerInfo, 0, len(r.peers))
	for _, p := range r.peers {
		out = append(out, livePeerInfo{
			ID:        p.ID,
			Name:      p.Name,
			IsHost:    p.IsHost,
			MicOn:     p.MicOn,
			CamOn:     p.CamOn,
			ChatMuted: p.ChatMuted,
		})
	}
	return out
}

func (r *LiveRoom) snapshot() map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return map[string]any{
		"code":              r.Code,
		"media_id":          r.MediaID,
		"title":             r.Title,
		"poster_url":        r.PosterURL,
		"stream_url":        r.StreamURL,
		"host_name":         r.HostName,
		"is_public":         r.IsPublic,
		"is_closed":         r.IsClosed,
		"permissions":       r.Permissions,
		"playing":           r.Playing,
		"position":          r.effectivePosition(),
		"rate":              r.Rate,
		"participant_count": len(r.peers),
		"participants":      r.peerListLocked(),
		"created_at":        r.CreatedAt,
	}
}

func (p *livePeer) sendJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed {
		return
	}
	select {
	case p.sendCh <- data:
	default:
	}
}

func (p *livePeer) close() {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	close(p.sendCh)
	_ = p.conn.Close()
}

func (r *LiveRoom) broadcast(msg any, excludePeerID string) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	r.mu.RLock()
	peers := make([]*livePeer, 0, len(r.peers))
	for id, p := range r.peers {
		if excludePeerID != "" && id == excludePeerID {
			continue
		}
		peers = append(peers, p)
	}
	r.mu.RUnlock()

	for _, p := range peers {
		p.closeMu.Lock()
		if !p.closed {
			select {
			case p.sendCh <- data:
			default:
			}
		}
		p.closeMu.Unlock()
	}
}

func (h *LiveHub) CreateRoom(w http.ResponseWriter, r *http.Request) {
	h.mu.RLock()
	enabled := h.roomsEnabled
	h.mu.RUnlock()
	if !enabled {
		httpx.Error(w, http.StatusForbidden, "rooms_disabled", "ساخت روم تماشای گروهی موقتاً توسط مدیریت بسته شده است")
		return
	}
	h.createRoomInternal(w, r)
}

func (h *LiveHub) AdminCreateRoom(w http.ResponseWriter, r *http.Request) {
	h.createRoomInternal(w, r)
}

func (h *LiveHub) createRoomInternal(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MediaID   string `json:"media_id"`
		Title     string `json:"title"`
		PosterURL string `json:"poster_url"`
		StreamURL string `json:"stream_url"`
		HostName  string `json:"host_name"`
		IsPublic  *bool  `json:"is_public"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	title := strings.TrimSpace(in.Title)
	streamURL := strings.TrimSpace(in.StreamURL)
	if title == "" || streamURL == "" {
		httpx.Error(w, http.StatusBadRequest, "validation_error", "title and stream_url are required")
		return
	}
	hostName := strings.TrimSpace(in.HostName)
	if hostName == "" {
		hostName = "میزبان گیت"
	}
	isPublic := true
	if in.IsPublic != nil {
		isPublic = *in.IsPublic
	}

	code := generateRoomCode()
	room := &LiveRoom{
		Code:        code,
		MediaID:     strings.TrimSpace(in.MediaID),
		Title:       title,
		PosterURL:   strings.TrimSpace(in.PosterURL),
		StreamURL:   streamURL,
		HostName:    hostName,
		IsPublic:    isPublic,
		Permissions: defaultRoomPermissions(),
		CreatedAt:   time.Now().UTC(),
		Rate:        1.0,
		UpdatedAt:   time.Now().UTC(),
		peers:       make(map[string]*livePeer),
	}

	h.mu.Lock()
	// Prune stale empty rooms older than 6 hours
	for k, existing := range h.rooms {
		existing.mu.RLock()
		empty := len(existing.peers) == 0 && time.Since(existing.UpdatedAt) > 6*time.Hour
		existing.mu.RUnlock()
		if empty {
			delete(h.rooms, k)
		}
	}
	h.rooms[code] = room
	h.mu.Unlock()

	httpx.JSON(w, http.StatusCreated, room.snapshot())
}

func (h *LiveHub) ListRooms(w http.ResponseWriter, r *http.Request) {
	h.mu.RLock()
	enabled := h.roomsEnabled
	out := make([]map[string]any, 0, len(h.rooms))
	for _, rm := range h.rooms {
		rm.mu.RLock()
		closed := rm.IsClosed
		rm.mu.RUnlock()
		if rm.IsPublic && !closed {
			out = append(out, rm.snapshot())
		}
	}
	h.mu.RUnlock()
	httpx.JSON(w, http.StatusOK, map[string]any{
		"rooms_enabled": enabled,
		"items":         out,
		"total":         len(out),
	})
}

func (h *LiveHub) AdminListRooms(w http.ResponseWriter, r *http.Request) {
	h.mu.RLock()
	enabled := h.roomsEnabled
	out := make([]map[string]any, 0, len(h.rooms))
	for _, rm := range h.rooms {
		out = append(out, rm.snapshot())
	}
	h.mu.RUnlock()
	httpx.JSON(w, http.StatusOK, map[string]any{
		"rooms_enabled": enabled,
		"items":         out,
		"total":         len(out),
	})
}

func (h *LiveHub) AdminToggleGlobalStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RoomsEnabled *bool `json:"rooms_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.RoomsEnabled == nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "rooms_enabled boolean is required")
		return
	}
	h.mu.Lock()
	h.roomsEnabled = *in.RoomsEnabled
	enabled := h.roomsEnabled
	h.mu.Unlock()
	httpx.JSON(w, http.StatusOK, map[string]any{"rooms_enabled": enabled})
}

func (h *LiveHub) AdminSetRoomClosed(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	var in struct {
		IsClosed *bool `json:"is_closed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.IsClosed == nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "is_closed boolean is required")
		return
	}
	h.mu.RLock()
	rm, ok := h.rooms[code]
	h.mu.RUnlock()
	if !ok {
		httpx.Error(w, http.StatusNotFound, "room_not_found", "اتاق یافت نشد")
		return
	}

	rm.mu.Lock()
	rm.IsClosed = *in.IsClosed
	var toDisconnect []*livePeer
	if rm.IsClosed {
		rm.Playing = false
		for _, p := range rm.peers {
			toDisconnect = append(toDisconnect, p)
		}
		rm.peers = make(map[string]*livePeer)
	}
	rm.mu.Unlock()

	if *in.IsClosed {
		for _, p := range toDisconnect {
			p.sendJSON(map[string]any{
				"type":    "room_closed",
				"message": "این اتاق توسط مدیریت بسته شد.",
			})
			p.close()
		}
	}
	httpx.JSON(w, http.StatusOK, rm.snapshot())
}

func (h *LiveHub) AdminDeleteRoom(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	h.mu.Lock()
	rm, ok := h.rooms[code]
	if ok {
		delete(h.rooms, code)
	}
	h.mu.Unlock()
	if !ok {
		httpx.Error(w, http.StatusNotFound, "room_not_found", "اتاق یافت نشد")
		return
	}
	rm.mu.Lock()
	rm.IsClosed = true
	var toDisconnect []*livePeer
	for _, p := range rm.peers {
		toDisconnect = append(toDisconnect, p)
	}
	rm.peers = make(map[string]*livePeer)
	rm.mu.Unlock()
	for _, p := range toDisconnect {
		p.sendJSON(map[string]any{
			"type":    "room_closed",
			"message": "این اتاق توسط مدیریت حذف شد.",
		})
		p.close()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *LiveHub) GetRoom(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	h.mu.RLock()
	rm, ok := h.rooms[code]
	h.mu.RUnlock()
	if !ok {
		httpx.Error(w, http.StatusNotFound, "room_not_found", "اتاق تماشای گروهی یافت نشد یا بسته شده است")
		return
	}
	rm.mu.RLock()
	closed := rm.IsClosed
	locked := rm.Permissions.Locked && len(rm.peers) > 0
	rm.mu.RUnlock()
	if closed {
		httpx.Error(w, http.StatusForbidden, "room_closed", "این اتاق بسته شده است")
		return
	}
	if locked {
		httpx.Error(w, http.StatusForbidden, "room_locked", "ورود به این اتاق توسط میزبان قفل شده است")
		return
	}
	httpx.JSON(w, http.StatusOK, rm.snapshot())
}

func (h *LiveHub) ServeWS(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "code")))
	h.mu.RLock()
	rm, ok := h.rooms[code]
	h.mu.RUnlock()
	if !ok {
		httpx.Error(w, http.StatusNotFound, "room_not_found", "room not found")
		return
	}
	rm.mu.RLock()
	closed := rm.IsClosed
	locked := rm.Permissions.Locked && len(rm.peers) > 0
	rm.mu.RUnlock()
	if closed {
		httpx.Error(w, http.StatusForbidden, "room_closed", "room is closed")
		return
	}
	if locked {
		httpx.Error(w, http.StatusForbidden, "room_locked", "room is locked by host")
		return
	}

	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	peerID := strings.TrimSpace(r.URL.Query().Get("peer_id"))
	if peerID == "" {
		peerID = fmt.Sprintf("p_%d", time.Now().UnixNano())
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "کاربر گیت"
	}

	rm.mu.Lock()
	isHost := len(rm.peers) == 0
	peer := &livePeer{
		ID:     peerID,
		Name:   name,
		IsHost: isHost,
		conn:   conn,
		sendCh: make(chan []byte, 64),
	}
	rm.peers[peerID] = peer
	rm.UpdatedAt = time.Now().UTC()
	initPeers := rm.peerListLocked()
	initHistory := append([]liveChatMsg(nil), rm.chatHistory...)
	initPlaying := rm.Playing
	initPos := rm.effectivePosition()
	initRate := rm.Rate
	initPerms := rm.Permissions
	rm.mu.Unlock()

	// Writer goroutine
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		defer peer.close()
		for {
			select {
			case msg, ok := <-peer.sendCh:
				if !ok {
					return
				}
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
					return
				}
			case <-ticker.C:
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					return
				}
			}
		}
	}()

	// Send initial room state to newly joined peer
	peer.sendJSON(map[string]any{
		"type":         "room_init",
		"self_id":      peerID,
		"is_host":      isHost,
		"playing":      initPlaying,
		"position":     initPos,
		"rate":         initRate,
		"permissions":  initPerms,
		"participants": initPeers,
		"chat_history": initHistory,
	})

	// Notify everyone else that peer joined
	rm.broadcast(map[string]any{
		"type": "peer_joined",
		"peer": livePeerInfo{
			ID:     peer.ID,
			Name:   peer.Name,
			IsHost: peer.IsHost,
		},
	}, peerID)

	// Reader loop
	defer func() {
		rm.mu.Lock()
		delete(rm.peers, peerID)
		rm.UpdatedAt = time.Now().UTC()
		rm.mu.Unlock()
		peer.close()
		rm.broadcast(map[string]any{
			"type":    "peer_left",
			"peer_id": peerID,
		}, peerID)
	}()

	conn.SetReadLimit(256 << 10) // 256KB for SDP/ICE
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		return nil
	})

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))

		var env struct {
			Type            string          `json:"type"`
			Position        float64         `json:"position"`
			Rate            float64         `json:"rate"`
			Playing         bool            `json:"playing"`
			Text            string          `json:"text"`
			Emoji           string          `json:"emoji"`
			TargetPeerID    string          `json:"target_peer_id"`
			Signal          json.RawMessage `json:"signal"`
			MicOn           bool            `json:"mic_on"`
			CamOn           bool            `json:"cam_on"`
			AllowChat       *bool           `json:"allow_chat"`
			AllowMic        *bool           `json:"allow_mic"`
			AllowCam        *bool           `json:"allow_cam"`
			AllowPlayerCtrl *bool           `json:"allow_player_ctrl"`
			AllowReactions  *bool           `json:"allow_reactions"`
			Locked          *bool           `json:"locked"`
			ChatMuted       *bool           `json:"chat_muted"`
			ForceMicOff     bool            `json:"force_mic_off"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}

		switch env.Type {
		case "sync_play", "sync_pause", "sync_seek":
			rm.mu.Lock()
			if !peer.IsHost && !rm.Permissions.AllowPlayerCtrl {
				rm.mu.Unlock()
				peer.sendJSON(map[string]any{
					"type":    "permission_denied",
					"message": "کنترل پخش ویدیو فقط در اختیار میزبان است.",
				})
				continue
			}
			if env.Type == "sync_play" {
				rm.Playing = true
			} else if env.Type == "sync_pause" {
				rm.Playing = false
			}
			rm.Position = env.Position
			if env.Rate > 0 {
				rm.Rate = env.Rate
			}
			rm.UpdatedAt = time.Now().UTC()
			playing := rm.Playing
			pos := rm.Position
			rate := rm.Rate
			rm.mu.Unlock()

			rm.broadcast(map[string]any{
				"type":     "sync_state",
				"playing":  playing,
				"position": pos,
				"rate":     rate,
				"by_peer":  peerID,
				"by_name":  peer.Name,
				"action":   env.Type,
			}, peerID)

		case "chat":
			rm.mu.RLock()
			canChat := peer.IsHost || (rm.Permissions.AllowChat && !peer.ChatMuted)
			rm.mu.RUnlock()
			if !canChat {
				peer.sendJSON(map[string]any{
					"type":    "permission_denied",
					"message": "ارسال پیام در چت توسط میزبان محدود شده است.",
				})
				continue
			}
			txt := strings.TrimSpace(env.Text)
			if txt == "" || len([]rune(txt)) > 500 {
				continue
			}
			msg := liveChatMsg{
				ID:        fmt.Sprintf("m_%d", time.Now().UnixNano()),
				PeerID:    peerID,
				Name:      peer.Name,
				Text:      txt,
				CreatedAt: time.Now().UTC(),
			}
			rm.mu.Lock()
			rm.chatHistory = append(rm.chatHistory, msg)
			if len(rm.chatHistory) > 80 {
				rm.chatHistory = rm.chatHistory[len(rm.chatHistory)-80:]
			}
			rm.mu.Unlock()
			rm.broadcast(map[string]any{
				"type":    "chat",
				"message": msg,
			}, "")

		case "reaction":
			rm.mu.RLock()
			canReact := peer.IsHost || rm.Permissions.AllowReactions
			rm.mu.RUnlock()
			if !canReact {
				continue
			}
			em := strings.TrimSpace(env.Emoji)
			if em == "" {
				continue
			}
			rm.broadcast(map[string]any{
				"type":    "reaction",
				"peer_id": peerID,
				"name":    peer.Name,
				"emoji":   em,
			}, "")

		case "media_state":
			rm.mu.Lock()
			mic := env.MicOn
			cam := env.CamOn
			if !peer.IsHost {
				if !rm.Permissions.AllowMic {
					mic = false
				}
				if !rm.Permissions.AllowCam {
					cam = false
				}
			}
			peer.MicOn = mic
			peer.CamOn = cam
			rm.mu.Unlock()
			rm.broadcast(map[string]any{
				"type":    "media_state",
				"peer_id": peerID,
				"mic_on":  mic,
				"cam_on":  cam,
			}, peerID)

		case "host_set_permissions":
			if !peer.IsHost {
				continue
			}
			rm.mu.Lock()
			if env.AllowChat != nil {
				rm.Permissions.AllowChat = *env.AllowChat
			}
			if env.AllowMic != nil {
				rm.Permissions.AllowMic = *env.AllowMic
				if !rm.Permissions.AllowMic {
					for _, p := range rm.peers {
						if !p.IsHost {
							p.MicOn = false
						}
					}
				}
			}
			if env.AllowCam != nil {
				rm.Permissions.AllowCam = *env.AllowCam
				if !rm.Permissions.AllowCam {
					for _, p := range rm.peers {
						if !p.IsHost {
							p.CamOn = false
						}
					}
				}
			}
			if env.AllowPlayerCtrl != nil {
				rm.Permissions.AllowPlayerCtrl = *env.AllowPlayerCtrl
			}
			if env.AllowReactions != nil {
				rm.Permissions.AllowReactions = *env.AllowReactions
			}
			if env.Locked != nil {
				rm.Permissions.Locked = *env.Locked
			}
			updatedPerms := rm.Permissions
			updatedPeers := rm.peerListLocked()
			rm.mu.Unlock()
			rm.broadcast(map[string]any{
				"type":         "permissions_updated",
				"permissions":  updatedPerms,
				"participants": updatedPeers,
			}, "")

		case "host_mute_peer":
			if !peer.IsHost {
				continue
			}
			targetID := strings.TrimSpace(env.TargetPeerID)
			rm.mu.Lock()
			target := rm.peers[targetID]
			if target != nil && !target.IsHost {
				if env.ChatMuted != nil {
					target.ChatMuted = *env.ChatMuted
				}
				if env.ForceMicOff {
					target.MicOn = false
				}
			}
			updatedPeers := rm.peerListLocked()
			rm.mu.Unlock()
			if target != nil && !target.IsHost {
				target.sendJSON(map[string]any{
					"type":          "moderation_update",
					"chat_muted":    target.ChatMuted,
					"force_mic_off": env.ForceMicOff,
				})
				rm.broadcast(map[string]any{
					"type":         "participants_updated",
					"participants": updatedPeers,
				}, "")
			}

		case "host_kick_peer":
			if !peer.IsHost {
				continue
			}
			targetID := strings.TrimSpace(env.TargetPeerID)
			rm.mu.Lock()
			target := rm.peers[targetID]
			if target != nil && !target.IsHost {
				delete(rm.peers, targetID)
			}
			rm.mu.Unlock()
			if target != nil && !target.IsHost {
				target.sendJSON(map[string]any{
					"type":    "kicked",
					"message": "شما توسط میزبان از اتاق خارج شدید.",
				})
				target.close()
				rm.broadcast(map[string]any{
					"type":    "peer_left",
					"peer_id": targetID,
				}, targetID)
			}

		case "host_close_room":
			if !peer.IsHost {
				continue
			}
			rm.mu.Lock()
			rm.IsClosed = true
			rm.Playing = false
			toClose := make([]*livePeer, 0, len(rm.peers))
			for _, p := range rm.peers {
				toClose = append(toClose, p)
			}
			rm.peers = make(map[string]*livePeer)
			rm.mu.Unlock()
			for _, p := range toClose {
				p.sendJSON(map[string]any{
					"type":    "room_closed",
					"message": "این اتاق توسط میزبان بسته شد.",
				})
				p.close()
			}
			return

		case "webrtc_offer", "webrtc_answer", "webrtc_ice":
			targetID := strings.TrimSpace(env.TargetPeerID)
			if targetID == "" {
				continue
			}
			rm.mu.RLock()
			target := rm.peers[targetID]
			rm.mu.RUnlock()
			if target != nil {
				target.sendJSON(map[string]any{
					"type":         env.Type,
					"from_peer_id": peerID,
					"from_name":    peer.Name,
					"signal":       env.Signal,
				})
			}
		}
	}
}
