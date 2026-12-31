package api

import (
	"context"
	"net/http"

	"github.com/errordlien/honeycomb/internal/stack"
)

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.Stack.Users(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var req stack.NewUser
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.startJob(w, "Create "+req.Username, func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.CreateUser(ctx, req, log)
	})
}

func (s *Server) changeUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req stack.UserAction
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	auditDetail(w, req.Action)
	s.startJob(w, "Change "+id, func(ctx context.Context, log func(string, ...any)) error {
		err := s.Stack.ChangeUser(ctx, id, req, log)
		// A new password or a closed account ends their sessions here too,
		// even when a later step failed.
		if req.Action == "password" || req.Action == "deactivate" {
			s.Auth.EndUser(id)
			if serr := s.Stack.SwarmSignOut(ctx, id); serr != nil {
				log("Warning: signing them out of Swarm's page: %v", serr)
			}
		}
		if err != nil || req.Action != "deactivate" {
			return err
		}
		if err := s.Stack.SwarmEnd(ctx, id); err != nil {
			log("Warning: stopping their assistant: %v", err)
		}
		// They can't sign in to delete their AI keys any more.
		if err := s.AI.Forget(ctx, id); err != nil {
			log("Warning: ending their AI access: %v", err)
		}
		return nil
	})
}

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request) {
	list, err := s.Stack.Invites(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": list})
}

func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Days int `json:"days"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	inv, err := s.Stack.CreateInvite(r.Context(), req.Days)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

func (s *Server) deleteInvite(w http.ResponseWriter, r *http.Request) {
	if err := s.Stack.DeleteInvite(r.Context(), r.PathValue("token")); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Stack.Usage(r.Context()))
}
