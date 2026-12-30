package stack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
