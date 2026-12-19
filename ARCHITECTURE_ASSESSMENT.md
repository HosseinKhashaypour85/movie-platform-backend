# Watch Party Feature - Architecture Assessment

## Current Project Architecture

### Technology Stack
- **Language**: Go 1.27.3
- **Router**: github.com/go-chi/chi/v5
- **Database**: MySQL with GORM ORM
- **Authentication**: JWT (HS256) with middleware
- **WebSocket**: github.com/gorilla/websocket v1.5.3
- **Configuration**: Environment variables with godotenv
- **Testing**: Standard Go testing package

### Module Structure Pattern
Each module follows a clean architecture:
```
modules/<module>/
├── model.go          # GORM models
├── repository.go     # Data access layer
├── service.go        # Business logic
├── handler.go        # HTTP handlers
├── routes.go         # Route registration
├── *_test.go         # Unit/integration tests
```

### Middleware Stack (applied globally)
1. RequestID - Unique request identification
2. Recover - Panic recovery with logging
3. SecurityHeaders - CSP, X-Frame-Options, etc.
4. BodyLimit - 1MB request body limit
5. Timeout - 15s request timeout
6. RateLimit - 120 req/min per IP
7. CORS - Origin validation against configured list

### Authentication
- JWT tokens with 15min default TTL
- Bearer token in Authorization header
- UserID and Role injected into request context
- `middleware.Auth()` protects routes
- `middleware.RequireRole()` for role-based access

### API Response Format
```json
// Success
{ "data": {...} }

// Error
{ "error": { "code": "error_code", "message": "Human readable message" } }
```

### Database Conventions
- Tables use `utf8mb4` charset with `utf8mb4_unicode_ci` collation
- Primary keys: `BIGINT UNSIGNED AUTO_INCREMENT`
- Timestamps: `DATETIME(3)` with UTC
- Soft deletes via `deleted_at` column where needed
- Foreign keys with `ON DELETE CASCADE` where appropriate
- Migrations: numbered `.up.sql` and `.down.sql` files in `migrations/`
- Auto-migration enabled in non-production environments

### Media Playback Architecture
- Signed HLS manifest URLs with HMAC-SHA256
- Scope-based signature for segment access
- Short TTL (5 minutes) for security
- CDN/edge must validate signatures
- Each playback request generates unique signed URL
- Assets linked to movies/episodes via `media_assets` table

## Watch Party Implementation Plan

### 1. Database Schema (New Migration: 0008_watch_party.up.sql)

**Tables:**
- `watch_rooms` - Room metadata and state
- `watch_room_members` - Room membership with roles
- `watch_room_states` - Current playback state (single row per room)

**Key Design Decisions:**
- Room ID: UUID (not auto-increment) for security and distribution
- Invite code: 8-character alphanumeric with high entropy
- Room status enum: `open`, `closed`, `expired`
- Member role enum: `host`, `member`
- Playback state stored in-memory with periodic DB persistence (not per-second)

### 2. Module Structure
```
modules/watchparty/
├── model.go           # GORM models
├── repository.go      # Data access
├── service.go         # Business logic
├── handler.go         # REST API handlers
├── routes.go          # Route registration
├── websocket.go       # WebSocket hub, connection handling
├── events.go          # Event types and serialization
├── broadcaster.go     # Event broadcasting (Redis/in-memory)
├── config.go          # Watch party configuration
├── model_test.go
├── repository_test.go
├── service_test.go
├── handler_test.go
├── websocket_test.go
```

### 3. WebSocket Architecture

**Connection Flow:**
1. Client connects to `/api/v1/watch-rooms/{id}/ws` with JWT in query param or header
2. Server validates JWT, room membership, room status
3. Upgrade to WebSocket with origin validation
4. Register client in room's client map
5. Send current room state (playback position, is_playing, server timestamp)
6. Start read/write pumps with ping/pong heartbeat

**Event Envelope:**
```json
{
  "type": "playback_updated",
  "roomId": "uuid",
  "userId": 123,
  "timestamp": 1234567890,
  "payload": {}
}
```

**Client→Server Events:**
- `play` - Host only
- `pause` - Host only
- `seek` - Host only (with position_seconds)
- `chat_message` - All members
- `reaction` - All members (controlled emoji set)
- `sync_request` - Request full state sync
- `ping` - Heartbeat response

**Server→Client Events:**
- `room_state` - Full state on join
- `playback_updated` - Play/pause/seek broadcast
- `member_joined` - New member notification
- `member_left` - Member departure
- `member_kicked` - Host removed member
- `host_changed` - Host transfer
- `chat_message` - Chat broadcast
- `reaction` - Reaction broadcast
- `room_closed` - Room terminated
- `error` - Error notifications
- `pong` - Heartbeat response

### 4. Playback Synchronization Strategy

**Authoritative State:** Server (in-memory, per room)
- Host actions update in-memory state immediately
- State broadcast to all members
- Periodic persistence to DB (every 10s or on significant changes)
- On join: send position + server timestamp + is_playing
- Client calculates: `position + (now - server_timestamp) * playback_rate` if playing

**Drift Handling:**
- Clients can request sync (`sync_request`)
- Server responds with authoritative state + timestamp
- Maximum position jump threshold before forced correction

### 5. Multi-Instance Support (Redis)

**Check for existing Redis:**
- No Redis currently in go.mod or config
- Will implement provider interface with in-memory adapter
- Document Redis requirements for production

**Broadcaster Interface:**
```go
type Broadcaster interface {
    Publish(roomID string, event Event) error
    Subscribe(roomID string) (<-chan Event, error)
    Close() error
}
```

### 6. Security Measures

1. **Authentication**: JWT required for all REST and WebSocket endpoints
2. **Authorization**: Room membership verified before WebSocket upgrade
3. **Invite Codes**: 8-char alphanumeric, rate-limited join attempts
4. **Origin Validation**: Strict CORS, WebSocket CheckOrigin against allowed origins
5. **Rate Limiting**: Per-user WebSocket message limits
6. **Input Validation**: Strict JSON decoding, unknown fields rejected
7. **Message Size Limits**: 16KB max WebSocket message
8. **Concurrent Safety**: Mutex-protected room/client maps
9. **No Host Token Sharing**: Each member gets own signed playback URL

### 7. Media Integration

**Flow:**
1. Room created with `asset_id` (movie or episode)
2. On join, each member requests playback URL via existing `/api/v1/playback/{kind}/{id}`
3. Server validates asset access per user
4. Each member receives unique signed HLS manifest
5. Synchronized via WebSocket playback events only

### 8. Configuration (Environment Variables)

```
WATCH_PARTY_MAX_MEMBERS=10
WATCH_PARTY_ROOM_TTL=4h
WATCH_PARTY_INVITE_CODE_LENGTH=8
WATCH_PARTY_STATE_PERSIST_INTERVAL=10s
WATCH_PARTY_WS_MESSAGE_LIMIT=16384
WATCH_PARTY_WS_PING_INTERVAL=30s
WATCH_PARTY_WS_PONG_TIMEOUT=10s
WATCH_PARTY_RATE_LIMIT_PER_MIN=60
```

### 9. Testing Strategy

- Unit tests for models, repository, service
- Integration tests for REST API
- WebSocket connection tests
- Race detector tests (`go test -race`)
- Concurrent join/leave tests
- Playback synchronization tests

### 10. Known Limitations & Future Work

1. **Redis not implemented** - In-memory broadcaster only works for single instance
2. **No chat history persistence** - Messages only in-memory during room lifetime
3. **Reactions not persisted** - Transient only
4. **No recording/playback of sessions** - Future enhancement
5. **Mobile background handling** - Client-side responsibility

---
*Assessment completed. Ready to implement.*