package docker

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConverse(t *testing.T) {
	started := make(chan struct{})
	var path string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/start") {
			if strings.Contains(r.URL.Path, "broken") {
				http.Error(w, `{"message":"no such runtime"}`, 400)
				return
			}
			close(started)
			w.WriteHeader(204)
			return
		}
		if strings.Contains(r.URL.Path, "gone") {
			http.Error(w, "{}", 404)
			return
		}
		path = r.URL.String()
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "tcp")
		w.WriteHeader(101)
		var conn net.Conn
		var rw *bufio.ReadWriter
		conn, rw, _ = http.NewResponseController(w).Hijack()
		defer conn.Close()
		if strings.Contains(path, "broken") {
			return
		}
		<-started
		got := make([]byte, 100_000)
		io.ReadFull(rw, got)
		for _, part := range []string{string(got[:5]), "!"} {
			head := make([]byte, 8)
			head[0] = 1
			binary.BigEndian.PutUint32(head[4:], uint32(len(part)))
			conn.Write(append(head, part...))
		}
	}))
	defer s.Close()
	c := &Client{http: s.Client(), base: s.URL}
	input := []byte("hello" + strings.Repeat("x", 99_995))
	output, err := c.Converse(t.Context(), "a", input, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := output(); err != nil || string(out) != "hello!" {
		t.Errorf("%q %v", out, err)
	}
	if path != "/containers/a/attach?stream=1&stdin=1&stdout=1" {
		t.Error(path)
	}
	if _, err := c.Converse(t.Context(), "broken", nil, 1000); err == nil || !strings.Contains(err.Error(), "no such runtime") {
		t.Error(err)
	}
	if _, err := c.Converse(t.Context(), "gone", nil, 1000); err != ErrNotFound {
		t.Error(err)
	}
}
