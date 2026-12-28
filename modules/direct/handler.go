package direct

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
	"movie-platform/modules/users"
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type wsClient struct {
	userID uint
	conn   *websocket.Conn
	send   chan []byte
}

type Hub struct {
	mu      sync.RWMutex
	clients map[uint]map[*wsClient]struct{}
}

func NewHub() *Hub {
	return &Hub{
		clients: make(map[uint]map[*wsClient]struct{}),
	}
}

func (h *Hub) register(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.userID] == nil {
		h.clients[c.userID] = make(map[*wsClient]struct{})
	}
	h.clients[c.userID][c] = struct{}{}
}

func (h *Hub) unregister(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set, ok := h.clients[c.userID]; ok {
		delete(set, c)
		if len(set) == 0 {
			delete(h.clients, c.userID)
		}
	}
	close(c.send)
}

func (h *Hub) IsOnline(userID uint) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients[userID]) > 0
}

func (h *Hub) PushToUser(userID uint, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	h.mu.RLock()
	set := h.clients[userID]
	targets := make([]*wsClient, 0, len(set))
	for c := range set {
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		select {
		case c.send <- data:
		default:
		}
	}
}

const maxDirectUploadSize = 35 << 20 // 35 MB

var directAllowedExts = map[string]string{
	".jpg":  "image",
	".jpeg": "image",
	".png":  "image",
	".webp": "image",
	".gif":  "image",
	".mp4":  "video",
	".webm": "video",
	".mov":  "video",
	".mp3":  "audio",
	".m4a":  "audio",
	".ogg":  "audio",
	".wav":  "audio",
}

type Handler struct {
	db        *gorm.DB
	hub       *Hub
	uploadDir string
}

func NewHandler(db *gorm.DB) *Handler {
	dir := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if dir == "" {
		dir = "/app/uploads"
	}
	return &Handler{
		db:        db,
		hub:       NewHub(),
		uploadDir: dir,
	}
}

func RegisterWSRoutes(r chi.Router, h *Handler, jwtSecret []byte, jwtIssuer string) {
	r.Get("/direct/media/{filename}", h.ServeMedia)
	r.Group(func(ws chi.Router) {
		ws.Use(middleware.Auth(jwtSecret, jwtIssuer))
		ws.Get("/direct/ws", h.ServeWS)
		ws.Post("/direct/upload", h.UploadMedia)
	})
}

func RegisterProtectedRoutes(r chi.Router, h *Handler) {
	r.Get("/direct/users/search", h.SearchUsers)
	r.Get("/direct/conversations", h.ListConversations)
	r.Get("/direct/unread-count", h.UnreadCount)
	r.Get("/direct/messages/{peerId}", h.ListMessages)
	r.Post("/direct/messages", h.SendMessage)
	r.Delete("/direct/messages/{id}", h.DeleteMessage)
}

func (h *Handler) ServeWS(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	client := &wsClient{
		userID: userID,
		conn:   conn,
		send:   make(chan []byte, 64),
	}
	h.hub.register(client)

	// Writer goroutine
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer func() {
			ticker.Stop()
			_ = conn.Close()
		}()
		for {
			select {
			case msg, open := <-client.send:
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if !open {
					_ = conn.WriteMessage(websocket.CloseMessage, []byte{})
					return
				}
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

	// Reader loop (handles ping/pong and typing indicator)
	defer func() {
		h.hub.unregister(client)
		_ = conn.Close()
	}()
	conn.SetReadLimit(16 << 10)
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		var evt struct {
			Type   string `json:"type"`
			PeerID uint   `json:"peer_id"`
		}
		if json.Unmarshal(raw, &evt) == nil && evt.Type == "typing" && evt.PeerID > 0 {
			h.hub.PushToUser(evt.PeerID, map[string]any{
				"type":    "typing",
				"user_id": userID,
			})
		}
	}
}

func displayPeer(u users.User) PeerSummary {
	name := strings.TrimSpace(u.Name)
	if name == "" {
		name = strings.TrimSpace(u.FirstName + " " + u.LastName)
	}
	username := ""
	if u.Username != nil {
		username = strings.TrimSpace(*u.Username)
	}
	if name == "" {
		if username != "" {
			name = "@" + username
		} else {
			name = "کاربر گیت"
		}
	}
	return PeerSummary{
		ID:       u.ID,
		Name:     name,
		Username: username,
	}
}

func (h *Handler) SearchUsers(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	q := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("q"), "@"))
	var rows []users.User
	tx := h.db.Where("id <> ? AND is_active = ?", me, true)
	if q != "" {
		like := "%" + q + "%"
		tx = tx.Where("username LIKE ? OR name LIKE ? OR first_name LIKE ? OR last_name LIKE ?", like, like, like, like)
	}
	if err := tx.Order("id DESC").Limit(25).Find(&rows).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not search users")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, u := range rows {
		p := displayPeer(u)
		out = append(out, map[string]any{
			"id":       p.ID,
			"name":     p.Name,
			"username": p.Username,
			"online":   h.hub.IsOnline(p.ID),
		})
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": out})
}

func (h *Handler) UnreadCount(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	var count int64
	_ = h.db.Model(&DirectMessage{}).Where("receiver_id = ? AND is_read = ?", me, false).Count(&count).Error
	httpx.JSON(w, http.StatusOK, map[string]any{"unread_count": count})
}

func (h *Handler) ListConversations(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	var msgs []DirectMessage
	if err := h.db.Where("sender_id = ? OR receiver_id = ?", me, me).
		Order("id DESC").
		Limit(500).
		Find(&msgs).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not load conversations")
		return
	}

	type convAgg struct {
		peerID      uint
		lastMsg     DirectMessage
		unreadCount int64
	}
	byPeer := make(map[uint]*convAgg)
	peerIDs := make([]uint, 0)
	for _, m := range msgs {
		peerID := m.SenderID
		if m.SenderID == me {
			peerID = m.ReceiverID
		}
		agg, exists := byPeer[peerID]
		if !exists {
			agg = &convAgg{peerID: peerID, lastMsg: m}
			byPeer[peerID] = agg
			peerIDs = append(peerIDs, peerID)
		}
		if m.ReceiverID == me && !m.IsRead {
			agg.unreadCount++
		}
	}

	if len(peerIDs) == 0 {
		httpx.JSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}

	var peerRows []users.User
	_ = h.db.Where("id IN ?", peerIDs).Find(&peerRows).Error
	peerMap := make(map[uint]PeerSummary, len(peerRows))
	for _, u := range peerRows {
		peerMap[u.ID] = displayPeer(u)
	}

	items := make([]map[string]any, 0, len(byPeer))
	for _, agg := range byPeer {
		p, ok := peerMap[agg.peerID]
		if !ok {
			p = PeerSummary{ID: agg.peerID, Name: "کاربر گیت"}
		}
		items = append(items, map[string]any{
			"peer":           p,
			"online":         h.hub.IsOnline(agg.peerID),
			"last_message":   agg.lastMsg.Body,
			"last_sender_id": agg.lastMsg.SenderID,
			"last_at":        agg.lastMsg.CreatedAt,
			"unread_count":   agg.unreadCount,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		ti := items[i]["last_at"].(time.Time)
		tj := items[j]["last_at"].(time.Time)
		return ti.After(tj)
	})
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) ListMessages(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	peerRaw, err := strconv.ParseUint(chi.URLParam(r, "peerId"), 10, 64)
	if err != nil || peerRaw == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_peer", "invalid peer id")
		return
	}
	peerID := uint(peerRaw)

	var peerUser users.User
	if err := h.db.First(&peerUser, peerID).Error; err != nil {
		httpx.Error(w, http.StatusNotFound, "peer_not_found", "user not found")
		return
	}

	// Mark incoming unread messages from peer as read
	res := h.db.Model(&DirectMessage{}).
		Where("sender_id = ? AND receiver_id = ? AND is_read = ?", peerID, me, false).
		Update("is_read", true)
	if res.RowsAffected > 0 {
		h.hub.PushToUser(peerID, map[string]any{
			"type":      "messages_read",
			"reader_id": me,
		})
	}

	var msgs []DirectMessage
	if err := h.db.Where("(sender_id = ? AND receiver_id = ?) OR (sender_id = ? AND receiver_id = ?)", me, peerID, peerID, me).
		Order("id DESC").
		Limit(120).
		Find(&msgs).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not load messages")
		return
	}
	// Reverse to chronological order
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"peer":   displayPeer(peerUser),
		"online": h.hub.IsOnline(peerID),
		"items":  msgs,
	})
}

func (h *Handler) UploadMedia(w http.ResponseWriter, r *http.Request) {
	if _, ok := middleware.UserIDFromContext(r.Context()); !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDirectUploadSize)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_upload", "file is too large (max 35MB) or invalid multipart upload")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "missing_file", "file field is required")
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	kind, ok := directAllowedExts[ext]
	if !ok {
		httpx.Error(w, http.StatusBadRequest, "unsupported_file_type", "only image, video, and audio files are allowed")
		return
	}

	targetDir := filepath.Join(h.uploadDir, "direct")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not prepare upload directory")
		return
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not generate filename")
		return
	}
	filename := hex.EncodeToString(rnd[:]) + ext
	fullPath := filepath.Join(targetDir, filename)

	dst, err := os.Create(fullPath)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not save uploaded file")
		return
	}
	defer dst.Close()

	written, err := io.Copy(dst, file)
	if err != nil {
		_ = os.Remove(fullPath)
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "failed writing uploaded file")
		return
	}

	httpx.JSON(w, http.StatusCreated, map[string]any{
		"url":        "/api/v1/direct/media/" + filename,
		"kind":       kind,
		"filename":   filename,
		"size_bytes": written,
	})
}

func (h *Handler) ServeMedia(w http.ResponseWriter, r *http.Request) {
	filename := filepath.Base(strings.TrimSpace(chi.URLParam(r, "filename")))
	if filename == "" || filename == "." || filename == ".." {
		httpx.Error(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	fullPath := filepath.Join(h.uploadDir, "direct", filename)
	if _, err := os.Stat(fullPath); err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=604800")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeFile(w, r, fullPath)
}

func previewForMedia(mediaRef string) string {
	ref := strings.TrimSpace(mediaRef)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "gate:movie:") || strings.HasPrefix(ref, "gate:series:") {
		return "🎬 فیلم / سریال اشتراکی"
	}
	if strings.HasPrefix(ref, "gate:music:") {
		return "🎵 موزیک اشتراکی"
	}
	if strings.HasPrefix(ref, "gate:book:") {
		return "📚 کتاب اشتراکی"
	}
	ext := strings.ToLower(filepath.Ext(strings.Split(ref, "?")[0]))
	switch directAllowedExts[ext] {
	case "image":
		return "📷 تصویر"
	case "video":
		return "🎥 ویدیو"
	case "audio":
		return "🎧 فایل صوتی"
	default:
		return "📎 فایل پیوست"
	}
}

func (h *Handler) SendMessage(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	var in struct {
		ReceiverID       uint   `json:"receiver_id"`
		ReceiverUsername string `json:"receiver_username"`
		Body             string `json:"body"`
		MediaRef         string `json:"media_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	in.Body = strings.TrimSpace(in.Body)
	in.MediaRef = strings.TrimSpace(in.MediaRef)
	if len(in.MediaRef) > 510 {
		in.MediaRef = in.MediaRef[:510]
	}
	if in.Body == "" && in.MediaRef == "" {
		httpx.Error(w, http.StatusBadRequest, "empty_message", "message body or media is required")
		return
	}
	if in.Body == "" {
		in.Body = previewForMedia(in.MediaRef)
	}
	if len([]rune(in.Body)) > 4000 {
		httpx.Error(w, http.StatusBadRequest, "message_too_long", "message must be under 4000 characters")
		return
	}

	var receiver users.User
	if in.ReceiverID > 0 {
		if err := h.db.First(&receiver, in.ReceiverID).Error; err != nil {
			httpx.Error(w, http.StatusNotFound, "peer_not_found", "receiver not found")
			return
		}
	} else if uname := strings.TrimSpace(strings.TrimPrefix(in.ReceiverUsername, "@")); uname != "" {
		if err := h.db.Where("username = ?", uname).First(&receiver).Error; err != nil {
			httpx.Error(w, http.StatusNotFound, "peer_not_found", "receiver not found")
			return
		}
	} else {
		httpx.Error(w, http.StatusBadRequest, "missing_receiver", "receiver_id or receiver_username is required")
		return
	}

	if receiver.ID == me {
		httpx.Error(w, http.StatusBadRequest, "self_message", "cannot message yourself")
		return
	}

	msg := DirectMessage{
		SenderID:   me,
		ReceiverID: receiver.ID,
		Body:       in.Body,
		MediaRef:   strings.TrimSpace(in.MediaRef),
		IsRead:     false,
		CreatedAt:  time.Now().UTC(),
	}
	if err := h.db.Create(&msg).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not save message")
		return
	}

	var sender users.User
	_ = h.db.First(&sender, me).Error
	event := map[string]any{
		"type":    "new_message",
		"message": msg,
		"sender":  displayPeer(sender),
	}
	h.hub.PushToUser(receiver.ID, event)
	h.hub.PushToUser(me, event)

	httpx.JSON(w, http.StatusCreated, msg)
}

func (h *Handler) DeleteMessage(w http.ResponseWriter, r *http.Request) {
	me, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid message id")
		return
	}
	var msg DirectMessage
	if err := h.db.First(&msg, id).Error; err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	if msg.SenderID != me {
		httpx.Error(w, http.StatusForbidden, "forbidden", "you can only delete your own messages")
		return
	}
	if err := h.db.Delete(&msg).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not delete message")
		return
	}
	event := map[string]any{
		"type":       "message_deleted",
		"message_id": msg.ID,
	}
	h.hub.PushToUser(msg.ReceiverID, event)
	h.hub.PushToUser(msg.SenderID, event)
	w.WriteHeader(http.StatusNoContent)
}
