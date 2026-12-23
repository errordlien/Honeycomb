package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func fake(t *testing.T) (*Client, string) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer pass" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/jwt/auth",service="container_registry",scope="x"`, srv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/jwt/auth", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "repository:mautrix/signal:pull" || r.URL.Query().Get("service") != "container_registry" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"token":"pass"}`)
	})
	mux.HandleFunc("/v2/mautrix/signal/tags/list", authed(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("last") {
		case "v":
			w.Header().Set("Link", `</v2/mautrix/signal/tags/list?n=1000&last=v26.11>; rel="next"`)
			fmt.Fprint(w, `{"name":"mautrix/signal","tags":["v0.2611.0","v26.11"]}`)
		case "v26.11":
			fmt.Fprint(w, `{"name":"mautrix/signal","tags":["v26.12"]}`)
		case "": // every tag, not in order
			fmt.Fprint(w, `{"name":"mautrix/signal","tags":["v26.12","latest","v26.11"]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	mux.HandleFunc("/v2/mautrix/signal/manifests/latest", authed(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "image.index") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
	}))
	c := New("test")
	c.Scheme = "http"
	return c, strings.TrimPrefix(srv.URL, "http://")
}

func TestTags(t *testing.T) {
	c, host := fake(t)
	got, err := c.Tags(context.Background(), host+"/mautrix/signal", "v")
	if err != nil || !slices.Equal(got, []string{"v0.2611.0", "v26.11", "v26.12"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := c.Tags(context.Background(), host+"/mautrix/nope", "v"); err == nil {
		t.Error("a missing repository has versions")
	}
}

func TestTagsFromAnUnsortedRegistry(t *testing.T) {
	c, host := fake(t)
	old := unsorted
	unsorted = host
	t.Cleanup(func() { unsorted = old })
	got, err := c.Tags(context.Background(), host+"/mautrix/signal", "v")
	if err != nil || !slices.Equal(got, []string{"v26.12", "v26.11"}) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDigest(t *testing.T) {
	c, host := fake(t)
	got, err := c.Digest(context.Background(), host+"/mautrix/signal", "latest")
	if err != nil || got != digest {
		t.Fatalf("%q %v", got, err)
	}
}
