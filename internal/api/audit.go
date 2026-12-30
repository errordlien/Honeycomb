package api

import (
	"net/http"
	"strings"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/jobs"
)

// auditWriter remembers how a request went, for the audit log.
type auditWriter struct {
	http.ResponseWriter
	status      int
	job, detail string
}

func (a *auditWriter) WriteHeader(code int) {
	if a.status == 0 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditWriter) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.ResponseWriter.Write(b)
}

func (a *auditWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// auditDetail adds what an entry should say beyond the address of the
// request. Never pass secrets or what people wrote.
func auditDetail(w http.ResponseWriter, detail string) {
	if a, ok := w.(*auditWriter); ok {
		a.detail = detail
	}
}

// asks are requests that only look something up, though they aren't GETs.
var asks = map[string]bool{
	"POST /api/checks":                true,
	"POST /api/config/{svc}/validate": true,
	"POST /api/updates/check":         true,
	"POST /api/auth/test-provider":    true,
	"POST /api/push/test":             true,
	"POST /api/calls/test":            true,
	"POST /api/restore/list":          true,
}

// audited runs fn and records it, if it could have changed something. For
// people who aren't the admin, only what worked is recorded, and only so much.
func (s *Server) audited(who string, admin bool, w http.ResponseWriter, r *http.Request, fn func(http.ResponseWriter)) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || asks[r.Pattern] {
		fn(w)
		return
	}
	aw := &auditWriter{ResponseWriter: w}
	fn(aw)
	e := audit.Entry{Who: who, From: s.remoteAddr(r), Action: r.Pattern, Detail: aw.detail, Job: aw.job, Result: audit.OK}
	switch {
	case aw.status >= 400:
		e.Result = audit.Failed
	case aw.job != "":
		e.Result = audit.Started
	case aw.status == 0:
		e.Result = audit.Failed // it gave up without an answer
	}
	// Not invites' tokens, which let people in.
	for _, name := range []string{"svc", "id", "device", "key"} {
		if v := r.PathValue(name); v != "" {
			e.On = strings.TrimSpace(e.On + " " + v)
		}
	}
	if p := r.PathValue("path"); p != "" {
		// A bridge login. Only which kind of step: the rest can hold the
		// person's phone number.
		segs := strings.Split(p, "/")
		n := 2
		if len(segs) > 2 && segs[1] == "login" {
			n = 3
		}
		e.Detail = strings.Join(segs[:min(n, len(segs))], "/")
	}
	if admin {
		s.Audit.Add(e)
	} else if e.Result != audit.Failed {
		s.Audit.AddLimited(e)
	}
}

// signIn records somebody signing in, or trying to.
func (s *Server) signIn(r *http.Request, who, how, result string) {
	e := audit.Entry{Who: who, From: s.remoteAddr(r), Action: "sign in", Detail: how, Result: result}
	if result == audit.OK && strings.HasSuffix(how, "My account") {
		// Anyone with an account can repeat these. Failed ones are slowed down
		// already, and ones to the admin side are always recorded.
		e.Action = "sign in to My account"
		s.Audit.AddLimited(e)
	} else {
		s.Audit.Add(e)
	}
}

// AuditJob records how a job ended, scheduled ones included.
func AuditJob(l *audit.Log) func(jobs.Job) {
	return func(j jobs.Job) {
		e := audit.Entry{Who: "honeycomb", Action: "job finished", Detail: j.Title, Job: j.ID, Result: audit.OK}
		if j.State == jobs.Failed {
			e.Result = audit.Failed
		}
		l.Add(e)
	}
}
