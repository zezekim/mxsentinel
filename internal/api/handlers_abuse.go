package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zezekim/mxsentinel/internal/abuse"
	pgstore "github.com/zezekim/mxsentinel/internal/store/postgres"
)

// Sender suspensions (cmd/abused writes, cmd/policyd enforces). See internal/abuse.
//
//	GET    /v1/abuse/suspensions?active=true      list (newest first)
//	POST   /v1/abuse/suspensions                  manual suspension {sasl_user, sender, hours, reason, mode}
//	POST   /v1/abuse/suspensions/{id}/release     end early; {"allowlist": true} also allowlists the pair
//	POST   /v1/abuse/suspensions/{id}/enforce     promote a dry-run detection to enforced
//	GET    /v1/abuse/allowlist
//	POST   /v1/abuse/allowlist                    {sasl_user, sender, note}
//	DELETE /v1/abuse/allowlist?sasl_user=&sender=
func (s *Server) registerAbuseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/abuse/suspensions", s.requireScope(ScopeRead, s.handleListSuspensions))
	mux.HandleFunc("POST /v1/abuse/suspensions", s.requireScope(ScopeWrite, s.handleCreateSuspension))
	mux.HandleFunc("POST /v1/abuse/suspensions/{id}/release", s.requireScope(ScopeWrite, s.handleReleaseSuspension))
	mux.HandleFunc("POST /v1/abuse/suspensions/{id}/enforce", s.requireScope(ScopeWrite, s.handleEnforceSuspension))
	mux.HandleFunc("GET /v1/abuse/allowlist", s.requireScope(ScopeRead, s.handleListSenderAllow))
	mux.HandleFunc("POST /v1/abuse/allowlist", s.requireScope(ScopeWrite, s.handleAddSenderAllow))
	mux.HandleFunc("DELETE /v1/abuse/allowlist", s.requireScope(ScopeWrite, s.handleRemoveSenderAllow))
}

func actorOf(r *http.Request) string {
	a, ok := authFromContext(r.Context())
	if !ok {
		return "api"
	}
	if a.UserID != "" {
		return "user:" + a.UserID
	}
	return "token:" + a.CredID
}

func (s *Server) handleListSuspensions(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.pg.ListSenderSuspensions(r.Context(), tenant, r.URL.Query().Get("active") == "true", limit)
	if err != nil {
		s.log.Error("list suspensions", "tenant_id", tenant, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list suspensions")
		return
	}
	if list == nil {
		list = []pgstore.SenderSuspension{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"suspensions": list, "count": len(list)})
}

func (s *Server) handleCreateSuspension(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	var req struct {
		SASLUser string `json:"sasl_user"`
		Sender   string `json:"sender"`
		Hours    int    `json:"hours"`
		Reason   string `json:"reason"`
		Mode     string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", "request body must be valid JSON")
		return
	}
	sasl, sender := abuse.Key(req.SASLUser, req.Sender)
	if !strings.Contains(sender, "@") {
		writeError(w, http.StatusBadRequest, "invalid_field", "sender must be an email address")
		return
	}
	if req.Hours <= 0 || req.Hours > 24*90 {
		req.Hours = 24
	}
	if req.Mode != "dryrun" {
		req.Mode = "enforce"
	}
	if req.Reason == "" {
		req.Reason = "suspended manually by operator"
	}
	sus, created, err := s.pg.SuspendSender(r.Context(), pgstore.SuspendSenderInput{
		TenantID: tenant, SASLUser: sasl, Sender: sender, Mode: req.Mode, Source: "manual",
		Rule: "manual", Reason: req.Reason, Detail: map[string]any{"by": actorOf(r)},
		Duration: time.Duration(req.Hours) * time.Hour,
	})
	if err != nil {
		s.log.Error("create suspension", "tenant_id", tenant, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to create suspension")
		return
	}
	if !created {
		writeError(w, http.StatusConflict, "already_suspended", "this sender already has an open suspension")
		return
	}
	writeJSON(w, http.StatusCreated, sus)
}

func (s *Server) handleReleaseSuspension(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	var req struct {
		Allowlist bool   `json:"allowlist"`
		Note      string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // body optional
	sus, found, err := s.pg.ReleaseSenderSuspension(r.Context(), tenant, r.PathValue("id"), actorOf(r))
	if err != nil {
		s.log.Error("release suspension", "tenant_id", tenant, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to release suspension")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no open suspension with that id")
		return
	}
	if req.Allowlist {
		if err := s.pg.AllowSender(r.Context(), pgstore.SenderAllowEntry{
			TenantID: tenant, SASLUser: sus.SASLUser, Sender: sus.Sender, Note: req.Note, CreatedBy: actorOf(r),
		}); err != nil {
			s.log.Error("allowlist on release", "tenant_id", tenant, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, sus)
}

func (s *Server) handleEnforceSuspension(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	ok, err := s.pg.PromoteSenderSuspension(r.Context(), tenant, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to enforce suspension")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no active suspension with that id")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"enforced": true})
}

func (s *Server) handleListSenderAllow(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	list, err := s.pg.ListSenderAllowlist(r.Context(), tenant)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list allowlist")
		return
	}
	if list == nil {
		list = []pgstore.SenderAllowEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": list, "count": len(list)})
}

func (s *Server) handleAddSenderAllow(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	var req struct {
		SASLUser string `json:"sasl_user"`
		Sender   string `json:"sender"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", "request body must be valid JSON")
		return
	}
	sasl, sender := abuse.Key(req.SASLUser, req.Sender)
	if !strings.Contains(sender, "@") {
		writeError(w, http.StatusBadRequest, "invalid_field", "sender must be an email address")
		return
	}
	if err := s.pg.AllowSender(r.Context(), pgstore.SenderAllowEntry{
		TenantID: tenant, SASLUser: sasl, Sender: sender, Note: req.Note, CreatedBy: actorOf(r),
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to add allowlist entry")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"allowed": true})
}

func (s *Server) handleRemoveSenderAllow(w http.ResponseWriter, r *http.Request) {
	tenant := s.tenant(r)
	sasl, sender := abuse.Key(r.URL.Query().Get("sasl_user"), r.URL.Query().Get("sender"))
	ok, err := s.pg.RemoveSenderAllow(r.Context(), tenant, sasl, sender)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to remove allowlist entry")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "allowlist entry not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
