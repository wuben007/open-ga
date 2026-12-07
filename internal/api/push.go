package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"rg/internal/model"
	"rg/internal/push"
)

// 推流地址只接受 go2rtc 有 consumer 实现的协议。主流平台都是 RTMP/RTMPS；
// rtsp:// 保留给「推到另一台 RTSP 服务器」的场景。
func normalizePushURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("请填写推流地址")
	}
	if len(raw) > 2048 {
		return "", errors.New("推流地址过长")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("推流地址格式不正确")
	}
	switch strings.ToLower(u.Scheme) {
	case "rtmp", "rtmps", "rtsp":
	case "":
		return "", errors.New("推流地址缺少协议，应以 rtmp:// 开头")
	default:
		return "", errors.New("暂不支持 " + u.Scheme + ":// 推流，请使用 rtmp:// 或 rtmps://")
	}
	if u.Host == "" {
		return "", errors.New("推流地址缺少主机名，例如 rtmp://push.example.com/live/密钥")
	}
	return raw, nil
}

// pushItem 是推流目标 + 运行态的组合，前端一次拿全。
func (s *Server) pushItem(t model.PushTarget, states map[int64]push.State) map[string]any {
	item := map[string]any{
		"id":      t.ID,
		"stream":  t.Stream,
		"url":     t.URL,
		"enabled": t.Enabled,
		"state":   "stopped",
	}
	if st, ok := states[t.ID]; ok {
		item["state"] = st.State
		if st.LastError != "" {
			item["last_error"] = st.LastError
		}
		if st.Since != "" {
			item["since"] = st.Since
		}
	}
	return item
}

// handleListPush 返回某一路流的推流目标与运行态。
func (s *Server) handleListPush(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.store.GetStream(name); err != nil {
		writeError(w, 404, "流不存在")
		return
	}
	targets, err := s.store.ListPushTargets(name)
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	states := map[int64]push.State{}
	if s.pushMgr != nil {
		states = s.pushMgr.Status(name)
	}
	items := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		items = append(items, s.pushItem(t, states))
	}
	writeJSON(w, 200, map[string]any{"targets": items})
}

// handleCreatePush 新增推流目标并立即尝试推流。
func (s *Server) handleCreatePush(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.store.GetStream(name); err != nil {
		writeError(w, 404, "流不存在")
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	dst, err := normalizePushURL(req.URL)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	t := model.PushTarget{Stream: name, URL: dst, Enabled: true}
	if err := s.store.CreatePushTarget(&t); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			writeError(w, 409, "该推流地址已存在")
			return
		}
		writeError(w, 400, err.Error())
		return
	}
	if s.pushMgr != nil {
		s.pushMgr.Add(t)
	}
	_ = s.store.AddLog("admin", "push_add", name, "target="+strconv.FormatInt(t.ID, 10))
	// Add 内部已同步把状态置为 connecting，这里立刻回显，前端不用等下一轮轮询
	states := map[int64]push.State{}
	if s.pushMgr != nil {
		states = s.pushMgr.Status(name)
	}
	writeJSON(w, 201, s.pushItem(t, states))
}

// handleUpdatePush 启用/停用推流目标。
func (s *Server) handleUpdatePush(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, 400, "推流目标 id 不合法")
		return
	}
	t, err := s.store.GetPushTarget(id)
	if err != nil {
		writeError(w, 404, "推流目标不存在")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if req.Enabled == nil {
		writeError(w, 400, "缺少 enabled")
		return
	}
	if err := s.store.SetPushTargetEnabled(id, *req.Enabled); err != nil {
		writeError(w, 500, err.Error())
		return
	}
	t.Enabled = *req.Enabled
	if s.pushMgr != nil {
		s.pushMgr.Enable(*t, t.Enabled)
	}
	action := "push_stop"
	if t.Enabled {
		action = "push_start"
	}
	_ = s.store.AddLog("admin", action, t.Stream, "target="+strconv.FormatInt(id, 10))
	states := map[int64]push.State{}
	if s.pushMgr != nil {
		states = s.pushMgr.Status(t.Stream)
	}
	writeJSON(w, 200, s.pushItem(*t, states))
}

// handleDeletePush 删除推流目标并断开连接。
func (s *Server) handleDeletePush(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, 400, "推流目标 id 不合法")
		return
	}
	t, err := s.store.GetPushTarget(id)
	if err != nil {
		writeError(w, 404, "推流目标不存在")
		return
	}
	if s.pushMgr != nil {
		s.pushMgr.StopTarget(id)
	}
	if err := s.store.DeletePushTarget(id); err != nil {
		writeError(w, 500, err.Error())
		return
	}
	_ = s.store.AddLog("admin", "push_delete", t.Stream, "target="+strconv.FormatInt(id, 10))
	writeJSON(w, 200, map[string]any{"ok": true})
}
