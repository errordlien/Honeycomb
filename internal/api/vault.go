package api

import (
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/vault"
)

// Storage for people's apps, part of the client API. Changes aren't in the
// activity log: an app makes one with every chat message.

// transfer is how long one file may take.
const transfer = 10 * time.Minute

// idle is how long an upload may send nothing. A phone that lost its
// connection would otherwise hold one of the person's places till the end.
var idle = 30 * time.Second

// steady gives up on an upload that stops, or takes longer than transfer.
type steady struct {
	io.ReadCloser
	conn *http.ResponseController
	end  time.Time
}

func (s steady) Read(p []byte) (int, error) {
	next := time.Now().Add(idle)
	if next.After(s.end) {
		next = s.end
	}
	s.conn.SetReadDeadline(next)
	return s.ReadCloser.Read(p)
}

func (s *Server) vaultRoutes(mux *http.ServeMux) {
	mux.Handle("GET "+clientPrefix+"/store/{app}", s.vaulted(s.vaultList))
	mux.Handle("GET "+clientPrefix+"/store/{app}/{name}", s.vaulted(s.vaultGet))
	mux.Handle("PUT "+clientPrefix+"/store/{app}/{name}", s.vaulted(s.vaultPut))
	mux.Handle("DELETE "+clientPrefix+"/store/{app}/{name}", s.vaulted(s.vaultDelete))
}

// vaulted is for when the admin hasn't turned storage off.
func (s *Server) vaulted(fn func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return s.tokenOnly(func(w http.ResponseWriter, r *http.Request, user string) {
		if !s.Vault.On() {
			clientErr(w, http.StatusNotFound, "M_UNRECOGNIZED", "this server doesn't store files for apps")
			return
		}
		fn(w, r, user)
	})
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
	case errors.Is(err, vault.ErrDisk):
		clientErr(w, http.StatusInsufficientStorage, "NET_HIVE_FULL", err.Error())
	case errors.Is(err, vault.ErrBusy):
		clientErr(w, http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", err.Error())
	case errors.As(err, &big):
		clientErr(w, http.StatusRequestEntityTooLarge, "M_TOO_LARGE", "that's too big to store")
	case errors.Is(err, os.ErrDeadlineExceeded):
		clientErr(w, http.StatusRequestTimeout, "M_UNKNOWN", "the upload stopped arriving")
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
	f, tag, err := s.Vault.Get(user, r.PathValue("app"), r.PathValue("name"))
	if err != nil {
		vaultErr(w, err)
		return
	}
	defer f.Close()
	w.Header().Set("ETag", `"`+tag+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if st, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(transfer))
	io.Copy(w, f)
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
	body := steady{http.MaxBytesReader(w, r.Body, vault.MaxItem), http.NewResponseController(w), time.Now().Add(transfer)}
	tag, err := s.Vault.Put(user, r.PathValue("app"), r.PathValue("name"), was, body, r.ContentLength)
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
