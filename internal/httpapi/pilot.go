package httpapi

import (
	"net/http"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/komari"
	"github.com/wang4386/CDT-Monitor/internal/pilot"
	"github.com/wang4386/CDT-Monitor/internal/pool"
)

func (s *Server) SetPilotService(ps *pilot.Service) {
	s.pilot = ps
}

func (s *Server) registerPilotRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/pilot/session", s.pilotSession)

	// Multi-account traffic pools
	mux.Handle("GET /api/v1/pilot/pools", s.require("admin", http.HandlerFunc(s.pilotListPools)))
	mux.Handle("POST /api/v1/pilot/pools", s.require("admin", http.HandlerFunc(s.pilotSavePool)))
	mux.Handle("PUT /api/v1/pilot/pools/{id}", s.require("admin", http.HandlerFunc(s.pilotSavePool)))
	mux.Handle("DELETE /api/v1/pilot/pools/{id}", s.require("admin", http.HandlerFunc(s.pilotDeletePool)))
	mux.Handle("POST /api/v1/pilot/pools/{id}/evaluate", s.require("admin", http.HandlerFunc(s.pilotEvaluatePool)))
	mux.Handle("POST /api/v1/pilot/pools/{id}/switch", s.require("admin", http.HandlerFunc(s.pilotSwitchPool)))

	// Gated debug endpoints (only active when CDT_DEBUG=1)
	mux.Handle("GET /api/v1/pilot/debug/traffic-overrides", s.require("admin", http.HandlerFunc(s.pilotListDebugTrafficOverrides)))
	mux.Handle("POST /api/v1/pilot/debug/accounts/{id}/traffic-override", s.require("admin", http.HandlerFunc(s.pilotSetDebugTrafficOverride)))
	mux.Handle("DELETE /api/v1/pilot/debug/accounts/{id}/traffic-override", s.require("admin", http.HandlerFunc(s.pilotClearDebugTrafficOverride)))
	mux.Handle("DELETE /api/v1/pilot/debug/traffic-overrides", s.require("admin", http.HandlerFunc(s.pilotClearDebugTrafficOverrides)))

	// Cloudflare DDNS records
	mux.Handle("GET /api/v1/pilot/ddns", s.require("admin", http.HandlerFunc(s.pilotListDDNS)))
	mux.Handle("POST /api/v1/pilot/ddns", s.require("admin", http.HandlerFunc(s.pilotSaveDDNS)))
	mux.Handle("PUT /api/v1/pilot/ddns/{id}", s.require("admin", http.HandlerFunc(s.pilotSaveDDNS)))
	mux.Handle("DELETE /api/v1/pilot/ddns/{id}", s.require("admin", http.HandlerFunc(s.pilotDeleteDDNS)))
	mux.Handle("POST /api/v1/pilot/ddns/{id}/sync", s.require("admin", http.HandlerFunc(s.pilotSyncDDNS)))

	// Komari integration config & node bindings
	mux.Handle("GET /api/v1/pilot/komari/config", s.require("admin", http.HandlerFunc(s.pilotGetKomariConfig)))
	mux.Handle("PUT /api/v1/pilot/komari/config", s.require("admin", http.HandlerFunc(s.pilotSaveKomariConfig)))
	mux.Handle("GET /api/v1/pilot/komari/nodes", s.require("admin", http.HandlerFunc(s.pilotListKomariNodes)))
	mux.Handle("GET /api/v1/pilot/komari/bindings", s.require("admin", http.HandlerFunc(s.pilotListKomariBindings)))
	mux.Handle("POST /api/v1/pilot/komari/bindings", s.require("admin", http.HandlerFunc(s.pilotSaveKomariBinding)))
	mux.Handle("DELETE /api/v1/pilot/komari/bindings/{accountId}", s.require("admin", http.HandlerFunc(s.pilotDeleteKomariBinding)))
	mux.Handle("POST /api/v1/pilot/komari/sync", s.require("admin", http.HandlerFunc(s.pilotSyncKomari)))
}

func (s *Server) pilotSession(w http.ResponseWriter, r *http.Request) {
	initialized, _ := s.store.IsInitialized(r.Context())
	_, viaPlugin := authenticatePluginToken(r)
	p, err := s.authenticate(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"initialized":   initialized,
		"authenticated": err == nil && p.admin,
		"via_plugin":    viaPlugin,
	})
}

func (s *Server) pilotListPools(w http.ResponseWriter, r *http.Request) {
	pools, err := s.store.ListPools(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_pools_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pools": pools})
}

func (s *Server) pilotSavePool(w http.ResponseWriter, r *http.Request) {
	var req pool.Pool
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if r.Method == http.MethodPut {
		id, ok := pathInt64(w, r, "id")
		if !ok {
			return
		}
		req.ID = id
	} else {
		req.ID = 0
	}
	id, err := s.store.SavePool(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_pool_failed", err.Error())
		return
	}
	if s.pilot != nil && !req.Enabled && id > 0 {
		s.pilot.CancelPool(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) pilotDeletePool(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	if s.pilot != nil {
		s.pilot.CancelPool(id)
	}
	if err := s.store.DeletePool(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "delete_pool_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) pilotEvaluatePool(w http.ResponseWriter, r *http.Request) {
	if s.pilot == nil {
		writeError(w, http.StatusServiceUnavailable, "pilot_unavailable", "调度服务未启动")
		return
	}
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	// Run asynchronously with detached context so 30s http.Server.WriteTimeout never aborts an ECS handoff.
	s.pilot.EvaluatePoolAsync(id)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"message":  "已提交后台评估，执行详情可在动作日志查看",
	})
}

func (s *Server) pilotSwitchPool(w http.ResponseWriter, r *http.Request) {
	if s.pilot == nil {
		writeError(w, http.StatusServiceUnavailable, "pilot_unavailable", "调度服务未启动")
		return
	}
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		TargetAccountID int64 `json:"target_account_id"`
		DryRun          bool  `json:"dry_run"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	preview, err := s.pilot.DryRunSwitchPool(r.Context(), id, req.TargetAccountID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_switch_target", err.Error())
		return
	}
	if req.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run": true,
			"preview": preview,
		})
		return
	}
	s.pilot.SwitchPoolAsync(id, req.TargetAccountID)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"preview":  preview,
		"message":  "已提交后台切换，执行详情可在动作日志查看",
	})
}

func (s *Server) requirePilotDebug(w http.ResponseWriter) bool {
	if s.pilot == nil || !s.pilot.DebugEnabled() {
		writeError(w, http.StatusNotFound, "debug_disabled", "调试接口未启用（需设置 CDT_DEBUG=1）")
		return false
	}
	return true
}

func (s *Server) pilotListDebugTrafficOverrides(w http.ResponseWriter, r *http.Request) {
	if !s.requirePilotDebug(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"overrides": s.pilot.ListTrafficOverrides(),
	})
}

func (s *Server) pilotSetDebugTrafficOverride(w http.ResponseWriter, r *http.Request) {
	if !s.requirePilotDebug(w) {
		return
	}
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		TrafficUsedGB float64 `json:"traffic_used_gb"`
		TTLSeconds    int     `json:"ttl_seconds"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ov, err := s.pilot.SetTrafficOverride(id, req.TrafficUsedGB, time.Duration(req.TTLSeconds)*time.Second)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_traffic_override", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) pilotClearDebugTrafficOverride(w http.ResponseWriter, r *http.Request) {
	if !s.requirePilotDebug(w) {
		return
	}
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	s.pilot.ClearTrafficOverride(id)
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true, "account_id": id})
}

func (s *Server) pilotClearDebugTrafficOverrides(w http.ResponseWriter, r *http.Request) {
	if !s.requirePilotDebug(w) {
		return
	}
	s.pilot.ClearTrafficOverride(0)
	writeJSON(w, http.StatusOK, map[string]any{"cleared_all": true})
}

func (s *Server) pilotListDDNS(w http.ResponseWriter, r *http.Request) {
	records, err := s.store.ListDDNSRecords(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records})
}

func (s *Server) pilotSaveDDNS(w http.ResponseWriter, r *http.Request) {
	var req ddns.RecordConfig
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if r.Method == http.MethodPut {
		id, ok := pathInt64(w, r, "id")
		if !ok {
			return
		}
		req.ID = id
	} else {
		req.ID = 0
	}
	id, err := s.store.SaveDDNSRecord(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (s *Server) pilotDeleteDDNS(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteDDNSRecord(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "delete_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) pilotSyncDDNS(w http.ResponseWriter, r *http.Request) {
	if s.pilot == nil {
		writeError(w, http.StatusServiceUnavailable, "pilot_unavailable", "调度服务未启动")
		return
	}
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	if err := s.pilot.SyncDDNSRecord(r.Context(), id); err != nil {
		writeError(w, http.StatusBadGateway, "sync_ddns_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"synced": true})
}

func (s *Server) pilotGetKomariConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetKomariConfig(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "get_komari_config_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) pilotSaveKomariConfig(w http.ResponseWriter, r *http.Request) {
	var req komari.Config
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := s.store.SaveKomariConfig(r.Context(), req); err != nil {
		writeError(w, http.StatusInternalServerError, "save_komari_config_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true})
}

func (s *Server) pilotListKomariNodes(w http.ResponseWriter, r *http.Request) {
	if s.pilot == nil {
		writeError(w, http.StatusServiceUnavailable, "pilot_unavailable", "调度服务未启动")
		return
	}
	nodes, err := s.pilot.ListKomariNodes(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "list_komari_nodes_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *Server) pilotListKomariBindings(w http.ResponseWriter, r *http.Request) {
	bindings, err := s.store.ListKomariBindings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_komari_bindings_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": bindings})
}

func (s *Server) pilotSaveKomariBinding(w http.ResponseWriter, r *http.Request) {
	var req komari.Binding
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := s.store.SaveKomariBinding(r.Context(), req); err != nil {
		writeError(w, http.StatusBadRequest, "save_komari_binding_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true})
}

func (s *Server) pilotDeleteKomariBinding(w http.ResponseWriter, r *http.Request) {
	accountID, ok := pathInt64(w, r, "accountId")
	if !ok {
		return
	}
	if err := s.store.DeleteKomariBinding(r.Context(), accountID); err != nil {
		writeError(w, http.StatusInternalServerError, "delete_komari_binding_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) pilotSyncKomari(w http.ResponseWriter, r *http.Request) {
	if s.pilot == nil {
		writeError(w, http.StatusServiceUnavailable, "pilot_unavailable", "调度服务未启动")
		return
	}
	if err := s.pilot.SyncKomariBindings(r.Context(), true); err != nil {
		writeError(w, http.StatusBadGateway, "sync_komari_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"synced": true})
}
