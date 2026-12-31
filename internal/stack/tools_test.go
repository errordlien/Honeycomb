package stack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/docker"
)

func TestAskSearch(t *testing.T) {
	answer := `{"results":[
		{"title":"One","url":"https://a.example/","content":"` + strings.Repeat("é", 2000) + `","publishedDate":"2026-12-01T00:00:00","score":1.5},
		{"title":"Bad","url":"javascript:alert(1)","content":""},
		{"title":"Two","url":"http://b.example/","content":null,"publishedDate":null}],
		"answers":["42",{"answer":"43","url":"x"}],
		"unresponsive_engines":[["brave","too many requests"]]}`
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 302 {
			w.Header().Set("Location", "http://169.254.169.254/")
		}
		w.WriteHeader(status)
		w.Write([]byte(answer))
	}))
	defer srv.Close()

	r, err := askSearch(t.Context(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Results) != 2 || r.Results[1].URL != "http://b.example/" || r.Results[0].Date != "2026-12-01" || len(r.Results[0].Text) > 1010 {
		t.Errorf("%+v", r.Results)
	}
	if strings.Join(r.Answers, " ") != "42 43" || r.Silent[0] != "brave: too many requests" {
		t.Errorf("%+v", r)
	}
	for _, status = range []int{302, 500} {
		if _, err := askSearch(t.Context(), srv.URL); err == nil {
			t.Error("took a", status)
		}
	}
	status, answer = 200, "<html>"
	if _, err := askSearch(t.Context(), srv.URL); err == nil {
		t.Error("took a web page")
	}
}

func TestSearchIsOff(t *testing.T) {
	if _, err := versionManager(t).Search(t.Context(), SearchQuery{Text: "x"}); err != ErrNoSearch {
		t.Error(err)
	}
}

func TestSearchAddress(t *testing.T) {
	for typed, want := range map[string]string{
		"192.168.1.10:8080":                      "http://192.168.1.10:8080",
		" https://s.example/ ":                   "https://s.example",
		"https://s.example/searxng/search?q=x#y": "https://s.example/searxng",
		"searxng:8080":                           "http://searxng:8080",
		"http://[fd00::1]:8080/":                 "http://[fd00::1]:8080",
		"":                                       "",
		"ftp://s.example":                        "",
		"http://":                                "",
		"http://me:secret@s.example":             "",
		"localhost:8080":                         "",
		"http://127.0.0.1:8080":                  "",
		"http://[::1]:8080":                      "",
		"javascript://s.example/":                "",
		"http://s.example/" + strings.Repeat("a", 600): "",
	} {
		got, err := SearchAddress(typed)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q gave %q, %v", typed, got, err)
		}
	}
}

// noContainers is a Docker with nothing in it.
type noContainers struct{ Docker }

func (noContainers) Inspect(context.Context, string) (*docker.ContainerInfo, error) {
	return nil, docker.ErrNotFound
}

func TestOwnSearch(t *testing.T) {
	status, answer, moved := 403, "", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/searxng/search" || r.URL.Query().Get("format") != "json" {
			w.WriteHeader(404)
			return
		}
		if moved != "" {
			w.Header().Set("Location", moved)
		}
		w.WriteHeader(status)
		w.Write([]byte(answer))
	}))
	m := versionManager(t)
	m.docker = noContainers{}
	quiet := func(string, ...any) {}
	fails := func(address, says string) {
		t.Helper()
		err := m.UseSearch(t.Context(), address, quiet)
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("wanted advice about %q, got %v", says, err)
		}
		if s := m.settings.Get().Tools; s.Search || s.SearchURL != "" {
			t.Error("switched to one that doesn't work")
		}
	}
	own := srv.URL + "/searxng"
	fails(own, "formats")
	status = 429
	fails(own, "limiter")
	status, moved = 302, "https://login.example/?token=secret"
	fails(own, "on to https://login.example/.")
	moved = ""
	for _, answer = range []string{"<html>", "{}"} {
		status = 200
		fails(own, "not like SearXNG")
	}
	fails(srv.URL, "no search page")
	fails("http://nowhere.invalid", "find that name")

	answer = `{"results":[{"title":"One","url":"https://a.example/"}]}`
	if err := m.UseSearch(t.Context(), own, quiet); err != nil {
		t.Fatal(err)
	}
	if s := m.settings.Get().Tools; !s.Search || s.RunsSearch() || s.SearchURL != own {
		t.Errorf("%+v", s)
	}
	for _, svc := range AllServices(m.settings.Get()) {
		if svc.Name == SearchService {
			t.Error("still lists its own")
		}
	}
	if r, err := m.Search(t.Context(), SearchQuery{Text: "x"}); err != nil || len(r.Results) != 1 {
		t.Error(r, err)
	}
	srv.Close()
	_, err := m.Search(t.Context(), SearchQuery{Text: "x"})
	if err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Error("tells everyone where it is:", err)
	}
	if got := m.TestSearch(t.Context()); got.OK || !strings.Contains(got.Detail, "Nothing answered") {
		t.Error(got)
	}
	// Turned off, it's still known for next time.
	if err := m.EnableSearch(t.Context(), false, quiet); err != nil || m.settings.Get().Tools.SearchURL != own {
		t.Error(err)
	}
}
