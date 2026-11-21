package httpapi

// notifications.go 实现 F-11 / T-2.4 / T-4.6 的站内通知端点。
// 标记已读的越权判定由 notify.UseCase.MarkRead 完成（不属本人返回 false → 403）。

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
)

type notificationJSON struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	RefID     string `json:"ref_id"`
	Payload   string `json:"payload"`
	ReadAt    string `json:"read_at"`
	CreatedAt string `json:"created_at"`
}

// ---- GET /api/v1/notifications（需登录，仅本人）----

func (s *server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Notify == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("notify useCase 未装配"))
		return
	}
	limit := s.parseLimit(r.URL.Query().Get("limit"))
	items, unread, err := s.deps.Notify.List(r.Context(), p.ID, limit)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	out := make([]notificationJSON, 0, len(items))
	for _, n := range items {
		out = append(out, notificationJSON{
			ID: n.ID, Kind: n.Kind, RefID: n.RefID, Payload: n.Payload,
			ReadAt: iso(n.ReadAt), CreatedAt: iso(n.CreatedAt),
		})
	}
	// F-11 §6 的 unread_count + X-01 §1.1 的通用包络（无 cursor：站内提示短列表）。
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items": out, "next_cursor": nil, "unread_count": unread,
	})
}

// ---- POST|PATCH /api/v1/notifications/{id}/read（仅本人，越权 403）----

func (s *server) handleMarkReadNotification(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Notify == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("notify useCase 未装配"))
		return
	}
	okRead, err := s.deps.Notify.MarkRead(r.Context(), p.ID, chi.URLParam(r, "id"))
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	if !okRead {
		writeError(w, r, http.StatusForbidden, "E-11-04", msgNoNotificationAccess, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}
