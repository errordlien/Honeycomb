package api

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/vault"
)

// Storage for people's apps, part of the client API. Changes aren't in the
// activity log: an app makes one with every chat message.

func (s *Server) vaultRoutes(mux *http.ServeMux) {
	mux.Handle("GET "+clientPrefix+"/store/{app}", s.tokenOnly(s.vaultList))
	mux.Handle("GET "+clientPrefix+"/store/{app}/{name}", s.tokenOnly(s.vaultGet))
	mux.Handle("PUT "+clientPrefix+"/store/{app}/{name}", s.tokenOnly(s.vaultPut))
	mux.Handle("DELETE "+clientPrefix+"/store/{app}/{name}", s.tokenOnly(s.vaultDelete))
}

func vaultErr(w http.ResponseWriter, err error) {
	var big *http.MaxBytesError
	switch {
	case errors.Is(err, vault.ErrMissing):
		clientErr(w, http.StatusNotFound, "M_NOT_FOUND", err.Error())
	case errors.Is(err, vault.ErrChanged):
		clientErr(w, http.StatusPreconditionFailed, "NET_HIVE_CHANGED", err.Error())
	case errors.Is(err, vault.ErrName):
		clientErr(w, http.StatusBadRequest, "M_INVALID_PARAM", err.Error())
	case errors.Is(err, vault.ErrFull):
		clientErr(w, http.StatusInsufficientStorage, "NET_HIVE_FULL", err.Error())
	case errors.As(err, &big):
		clientErr(w, http.StatusRequestEntityTooLarge, "M_TOO_LARGE", "that's too big to store")
	default:
		log.Printf("App storage: %v", err)
		clientErr(w, http.StatusInternalServerError, "M_UNKNOWN", "Honeycomb couldn't read or write its storage")
	}
}

func (s *Server) vaultList(w http.ResponseWriter, r *http.Request, user string) {
	wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	out, err := s.Vault.List(r.Context(), user, r.PathValue("app"), r.URL.Query().Get("after"), time.Duration(min(max(wait, 0), 50))*time.Second)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		vaultErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) vaultGet(w http.ResponseWriter, r *http.Request, user string) {
	data, tag, err := s.Vault.Get(user, r.PathValue("app"), r.PathValue("name"))
	if err != nil {
		vaultErr(w, err)
		return
	}
	w.Header().Set("ETag", `"`+tag+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

// version reads which version a change is based on: If-Match with its tag,
// or If-None-Match: * for a new file.
func version(r *http.Request) (string, bool) {
	// A proxy that compresses can mark the tag as weak.
	if tag := strings.Trim(strings.TrimPrefix(r.Header.Get("If-Match"), "W/"), `"`); tag != "" {
		return tag, true
	}
	return "", r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*"
}

func (s *Server) vaultPut(w http.ResponseWriter, r *http.Request, user string) {
	was, ok := version(r)
	if !ok {
		clientErr(w, http.StatusPreconditionRequired, "M_MISSING_PARAM", "say which version this replaces")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, vault.MaxItem))
	if err != nil {
		vaultErr(w, err)
		return
	}
	tag, err := s.Vault.Put(user, r.PathValue("app"), r.PathValue("name"), was, data)
	if err != nil {
		vaultErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"tag": tag})
}

func (s *Server) vaultDelete(w http.ResponseWriter, r *http.Request, user string) {
	was, ok := version(r)
	if !ok {
		clientErr(w, http.StatusPreconditionRequired, "M_MISSING_PARAM", "say which version to delete")
		return
	}
	if err := s.Vault.Delete(user, r.PathValue("app"), r.PathValue("name"), was); err != nil {
		vaultErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}
