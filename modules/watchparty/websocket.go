package watchparty

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 16384
)

func newUpgrader(allowedOrigins []string) websocket.Upgrader {
	allowed := make(map[string]bool)
	for _, o := range allowedOrigins {
		allowed[o] = true
	}
	return websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			if origin == "" {
				return false
			}
			return allowed[origin]
		},
	}
}

type wsClient struct {
	hub      *WSHub
	conn     *websocket.Conn
	send     chan []byte
	roomID   string
	userID   uint
	userName string
	mu       sync.Mutex
	closed   bool
}

type WSHub struct {
	service     *Service
	logger      *slog.Logger
	cfg         Config
	rooms       map[string]*wsRoom
	mu          sync.RWMutex
	broadcaster Broadcaster
	upgrader    websocket.Upgrader
}

type wsRoom struct {
	id       string
	clients  map[uint]*wsClient
	mu       sync.RWMutex
	hub      *WSHub
	ctx      context.Context
	cancel   context.CancelFunc
	stateSub <-chan []byte
	unsub    func()
}

func NewWSHub(service *Service, logger *slog.Logger, cfg Config, broadcaster Broadcaster, allowedOrigins []string) *WSHub {
	return &WSHub{
		service:     service,
		logger:      logger,
		cfg:         cfg,
		rooms:       make(map[string]*wsRoom),
		broadcaster: broadcaster,
		upgrader:    newUpgrader(allowedOrigins),
	}
}

func (h *WSHub) HandleWebSocket(w http.ResponseWriter, r *http.Request) {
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
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	member, err := h.service.repo.FindMember(r.Context(), roomID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 403, "forbidden", "not a member of this room")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	if room.Status != RoomStatusOpen || room.ExpiresAt.Before(time.Now().UTC()) {
		httpx.Error(w, 409, "room_closed", "room is not accepting connections")
		return
	}

	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.logger.Debug("websocket upgrade failed", "error", err)
		return
	}

	client := &wsClient{
		hub:      h,
		conn:     conn,
		send:     make(chan []byte, 256),
		roomID:   roomID,
		userID:   userID,
		userName: member.User.Name,
	}

	roomWS := h.getOrCreateRoom(roomID)
	roomWS.addClient(client)

	syncData, err := h.service.SyncState(r.Context(), roomID, userID)
	if err == nil {
		client.write(syncData)
	}

	go client.writePump()
	client.readPump()
}

func (h *WSHub) getOrCreateRoom(roomID string) *wsRoom {
	h.mu.Lock()
	defer h.mu.Unlock()

	if room, ok := h.rooms[roomID]; ok {
		return room
	}

	ctx, cancel := context.WithCancel(context.Background())
	room := &wsRoom{
		id:      roomID,
		clients: make(map[uint]*wsClient),
		hub:     h,
		ctx:     ctx,
		cancel:  cancel,
	}

	if h.broadcaster != nil {
		sub, unsub, err := h.broadcaster.Subscribe(ctx, roomID)
		if err == nil {
			room.stateSub = sub
			room.unsub = unsub
			go room.broadcastLoop()
		}
	}

	h.rooms[roomID] = room
	return room
}

func (h *WSHub) removeRoom(roomID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room, ok := h.rooms[roomID]; ok {
		room.cancel()
		if room.unsub != nil {
			room.unsub()
		}
		delete(h.rooms, roomID)
	}
}

func (r *wsRoom) addClient(c *wsClient) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.clients[c.userID]; ok {
		existing.close()
	}
	r.clients[c.userID] = c
}

func (r *wsRoom) removeClient(userID uint) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.clients, userID)
	if len(r.clients) == 0 {
		go func() {
			time.Sleep(30 * time.Second)
			r.hub.mu.Lock()
			defer r.hub.mu.Unlock()
			if room, ok := r.hub.rooms[r.id]; ok && len(room.clients) == 0 {
				r.hub.removeRoom(r.id)
			}
		}()
	}
}

func (r *wsRoom) broadcast(msg []byte, exclude uint) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for uid, client := range r.clients {
		if uid != exclude {
			client.write(msg)
		}
	}
}

func (r *wsRoom) broadcastLoop() {
	for {
		select {
		case msg, ok := <-r.stateSub:
			if !ok {
				return
			}
			r.broadcast(msg, 0)
		case <-r.ctx.Done():
			return
		}
	}
}

func (c *wsClient) readPump() {
	defer func() {
		c.hub.getOrCreateRoom(c.roomID).removeClient(c.userID)
		c.close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, message, err := c.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				c.hub.logger.Debug("websocket error", "room_id", c.roomID, "user_id", c.userID, "error", err)
			}
			break
		}

		c.handleMessage(message)
	}
}

func (c *wsClient) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *wsClient) write(msg []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	select {
	case c.send <- msg:
	default:
		c.hub.logger.Debug("client send buffer full", "room_id", c.roomID, "user_id", c.userID)
	}
}

func (c *wsClient) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.send)
	c.mu.Unlock()
	c.conn.Close()
}

func (c *wsClient) handleMessage(data []byte) {
	env, err := ParseEvent(data)
	if err != nil {
		c.writeError("invalid_event", "malformed event")
		return
	}

	ctx := context.Background()

	switch env.Type {
	case EventTypePlay:
		c.handlePlay(ctx)
	case EventTypePause:
		c.handlePause(ctx)
	case EventTypeSeek:
		c.handleSeek(ctx, env.Payload)
	case EventTypeChatMessage:
		c.handleChatMessage(ctx, env.Payload)
	case EventTypeReaction:
		c.handleReaction(ctx, env.Payload)
	case EventTypeSyncRequest:
		c.handleSyncRequest(ctx)
	case EventTypePing:
		c.writePong()
	default:
		c.writeError("unknown_event", "unsupported event type: "+env.Type)
	}
}

func (c *wsClient) handlePlay(ctx context.Context) {
	room, err := c.hub.service.GetRoom(ctx, c.roomID)
	if err != nil {
		return
	}
	state := room.State
	if state == nil {
		state, _ = c.hub.service.repo.GetOrCreateState(ctx, c.roomID)
	}

	err = c.hub.service.UpdatePlaybackState(ctx, c.roomID, c.userID, true, state.PositionSeconds, state.PlaybackRate)
	if err != nil && err != ErrNotHost {
		c.writeError("playback_error", err.Error())
	}
}

func (c *wsClient) handlePause(ctx context.Context) {
	room, err := c.hub.service.GetRoom(ctx, c.roomID)
	if err != nil {
		return
	}
	state := room.State
	if state == nil {
		state, _ = c.hub.service.repo.GetOrCreateState(ctx, c.roomID)
	}

	err = c.hub.service.UpdatePlaybackState(ctx, c.roomID, c.userID, false, state.PositionSeconds, state.PlaybackRate)
	if err != nil && err != ErrNotHost {
		c.writeError("playback_error", err.Error())
	}
}

func (c *wsClient) handleSeek(ctx context.Context, payload json.RawMessage) {
	var seek SeekPayload
	if err := json.Unmarshal(payload, &seek); err != nil {
		c.writeError("invalid_payload", "invalid seek payload")
		return
	}

	err := c.hub.service.SeekPlayback(ctx, c.roomID, c.userID, seek.PositionSeconds)
	if err != nil && err != ErrNotHost {
		c.writeError("playback_error", err.Error())
	}
}

func (c *wsClient) handleChatMessage(ctx context.Context, payload json.RawMessage) {
	var chat struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(payload, &chat); err != nil {
		c.writeError("invalid_payload", "invalid chat payload")
		return
	}
	if len(chat.Content) > 500 {
		c.writeError("message_too_long", "message exceeds 500 characters")
		return
	}

	err := c.hub.service.SendChatMessage(ctx, c.roomID, c.userID, chat.Content)
	if err != nil {
		c.writeError("chat_error", err.Error())
	}
}

func (c *wsClient) handleReaction(ctx context.Context, payload json.RawMessage) {
	var reaction struct {
		Reaction string `json:"reaction"`
	}
	if err := json.Unmarshal(payload, &reaction); err != nil {
		c.writeError("invalid_payload", "invalid reaction payload")
		return
	}
	if !IsValidReaction(reaction.Reaction) {
		c.writeError("invalid_reaction", "invalid reaction type")
		return
	}

	err := c.hub.service.SendReaction(ctx, c.roomID, c.userID, reaction.Reaction)
	if err != nil {
		c.writeError("reaction_error", err.Error())
	}
}

func (c *wsClient) handleSyncRequest(ctx context.Context) {
	data, err := c.hub.service.SyncState(ctx, c.roomID, c.userID)
	if err != nil {
		c.writeError("sync_error", err.Error())
		return
	}
	c.write(data)
}

func (c *wsClient) writeError(code, message string) {
	payload := ErrorPayload{Code: code, Message: message}
	data, _ := NewEvent(EventTypeError, c.roomID, 0, payload)
	c.write(data)
}

func (c *wsClient) writePong() {
	data, _ := NewEvent(EventTypePong, c.roomID, 0, nil)
	c.write(data)
}