package telegramarchive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClassifyForwardError(t *testing.T) {
	cases := []struct {
		code         int
		desc         string
		chatVerified bool
		want         botForwardStatus
	}{
		{429, "Too Many Requests: retry after 5", true, fwdRateLimited},
		{400, "Bad Request: the message can't be forwarded", true, fwdProtected},
		{400, "Bad Request: message to forward not found", true, fwdNotFound},
		{403, "Forbidden: bot was blocked by the user", true, fwdAdminBlocked},
		{400, "Bad Request: chat not found", true, fwdAdminBlocked},
		{400, "Bad Request: chat not found", false, fwdChatInaccessible},
		{400, "Bad Request: not enough rights to send messages", false, fwdChatInaccessible},
	}
	for _, tc := range cases {
		got := classifyForwardError(tc.code, tc.desc, tc.chatVerified)
		if got != tc.want {
			t.Errorf("classifyForwardError(%d, %q, %v) = %v, want %v", tc.code, tc.desc, tc.chatVerified, got, tc.want)
		}
	}
}

func TestFindLatestChannelMsgID(t *testing.T) {
	const trueLatest = 317
	// Simulate a channel where early posts 1..4 and post 100 were deleted.
	deleted := map[int]bool{1: true, 2: true, 3: true, 4: true, 100: true, 250: true}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/botTEST/forwardMessage":
			var req struct {
				MessageID int `json:"message_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.MessageID >= 1 && req.MessageID <= trueLatest && !deleted[req.MessageID] {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"result": map[string]any{
						"message_id": 9999,
						"caption":    "test movie",
					},
				})
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          false,
				"description": "Bad Request: message to forward not found",
			})
		case "/botTEST/deleteMessage":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &Handler{
		cfg: Config{
			Token:      "TEST",
			APIBaseURL: srv.URL,
			AdminIDs:   map[int64]bool{12345: true},
		},
		apiClient: srv.Client(),
	}

	var preferred int64
	cache := make(map[int]*Message)
	latest, st, desc := h.findLatestChannelMsgID(context.Background(), int64(-100123456), 0, &preferred, true, cache)
	if st != fwdOK {
		t.Fatalf("expected fwdOK, got status=%v desc=%q", st, desc)
	}
	if latest != trueLatest {
		t.Fatalf("expected latest=%d, got %d", trueLatest, latest)
	}
	if preferred != 12345 {
		t.Errorf("expected preferredAdmin=12345, got %d", preferred)
	}
	if len(cache) == 0 {
		t.Errorf("expected discovered messages to be cached")
	}
}
