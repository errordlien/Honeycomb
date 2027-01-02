package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/errordlien/honeycomb/internal/box"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/gate"
)

func TestPublic(t *testing.T) {
	for address, want := range map[string]bool{
		"1.1.1.1": true, "93.184.215.14": true, "::ffff:1.1.1.1": true,
		"127.0.0.1": false, "10.0.0.1": false, "172.17.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false,
		"0.0.0.0": false, "224.0.0.1": false, "255.255.255.255": false, "198.18.0.1": false, "::1": false, "::ffff:10.0.0.1": false, "2606:4700:4700::1111": false,
	} {
		if gate.Public(netip.MustParseAddr(address)) != want {
			t.Error(address, "public:", !want)
		}
	}
}

func TestGateStaysOutside(t *testing.T) {
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "the router") }))
	defer inside.Close()
	via := func(g *gate.Gate) (*http.Client, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go g.Serve(ln)
		at, _ := url.Parse("http://" + ln.Addr().String())
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(at), DisableKeepAlives: true}}, func() { ln.Close() }
	}
	real, done := via(gate.New(gate.Outside.DialContext))
	defer done()
	resp, err := real.Get(inside.URL)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != 403 || strings.Contains(string(body), "router") {
		t.Error("plain http reached a private address:", resp.StatusCode, string(body))
	}
	if _, err := real.Get("https://127.0.0.1:443/"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Error("a tunnel reached a private address:", err)
	}

	// And what may pass does, both ways.
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) }))
	defer secure.Close()
	to := func(address string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}
	}
	open, done := via(gate.New(to(secure.Listener.Addr().String())))
	defer done()
	open.Transport.(*http.Transport).TLSClientConfig = secure.Client().Transport.(*http.Transport).TLSClientConfig
	resp, err = open.Post("https://example.com/", "text/plain", strings.NewReader(strings.Repeat("x", 1<<20)))
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); len(body) != 1<<20 {
		t.Error("lost some on the way:", len(body))
	}
	plain, done := via(gate.New(to(inside.Listener.Addr().String())))
	defer done()
	resp, err = plain.Get("http://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); string(body) != "the router" {
		t.Error(string(body))
	}
}

func TestNames(t *testing.T) {
	if nameOf("@a:x") == nameOf("@b:x") || strings.Contains(nameOf("@a:x"), "a:x") {
		t.Error("names say who it is, or are shared")
	}
}

func TestSearchesTakeTurns(t *testing.T) {
	usual := searchWait
	searchWait = 0
	defer func() { searchWait = usual }()
	r := New(nil, nil, t.TempDir())
	ask := func(name, user string) bool { return r.admit(&one{name: name, asker: nameOf(user)}) }
	r.of("@a:x") // their own doesn't count
	if !ask("1", "@a:x") || !ask("2", "@a:x") || ask("3", "@a:x") {
		t.Error("one person gets two")
	}
	if _, _, err := r.Search(t.Context(), "@a:x"); err != ErrSearching {
		t.Error(err)
	}
	if !ask("4", "@b:x") || !ask("5", "@c:x") || ask("6", "@d:x") {
		t.Error("four run at once")
	}
	r = New(nil, func() string { return "" }, t.TempDir())
	for i := range 2 {
		r.people[fmt.Sprint(i)] = &one{asker: nameOf("@a:x"), window: r.out}
	}
	if !r.admit(&one{name: "7", asker: nameOf("@a:x")}) {
		t.Error("apps that are shown keep a question waiting")
	}
	if _, _, err := r.Preview(t.Context(), "@a:x", "space", r.out); err != ErrShowing {
		t.Error("one person gets to see two:", err)
	}
	if _, _, err := r.Preview(t.Context(), "@b:x", "space", r.out); err == nil || len(r.people) != 3 {
		t.Error("one that didn't start still takes room:", err, len(r.people))
	}
}

func TestSearchesKeepNothing(t *testing.T) {
	r := New(nil, nil, t.TempDir())
	theirs := r.spec(&one{name: "a", own: "10.0.0.2"}, false)
	search := r.spec(&one{name: "b", own: "10.0.0.2", asker: "a"}, false)
	if !strings.Contains(theirs.Entrypoint[2], "save") || strings.Contains(search.Entrypoint[2], "save") || strings.Contains(search.Entrypoint[2], "load") {
		t.Error("a search gets or hands back what a person's browser keeps")
	}
}

// TestReal runs two people's browsers in real Docker. It has to run in a
// container itself: see tests/browser.sh.
func TestReal(t *testing.T) {
	self := os.Getenv("HONEYCOMB_BROWSER_SELF")
	if self == "" {
		t.Skip("HONEYCOMB_BROWSER_SELF isn't set")
	}
	dc, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := context.WithTimeout(context.Background(), 4*time.Minute)
	defer done()
	local := "/data"
	r := New(dc, func() string { return self }, local)
	key := box.NewKey()
	r.Clean(ctx)
	defer r.StopAll(ctx)

	// A site that signs people in with a cookie.
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := r.URL.Query().Get("in"); name != "" {
			http.SetCookie(w, &http.Cookie{Name: "who", Value: name, MaxAge: 86400, Path: "/"})
		}
		who := "nobody"
		if c, err := r.Cookie("who"); err == nil {
			who = c.Value
		}
		fmt.Fprintf(w, "<title>%s</title>", who)
	}))
	defer site.Close()
	out := func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "site.test:80" {
			return net.Dial("tcp", site.Listener.Addr().String())
		}
		return gate.Outside.DialContext(ctx, network, address)
	}
	r.out = out
	// Honeycomb's own pages, on every address as usual.
	admin, err := net.Listen("tcp", ":8080")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(r.Guard(admin), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<title>admin</title>") }))

	title := func(line *websocket.Conn, address string) string {
		t.Helper()
		tab := &tab{t: t, ctx: ctx, line: line}
		tab.open()
		return tab.title(address)
	}
	a, leaveA, err := r.Connect(ctx, "@a:x", key)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Strong() {
		t.Error("Chromium's own sandbox isn't in use")
	}
	if got := title(a, "http://site.test/?in=ann"); got != "nobody" {
		t.Fatal(got)
	}
	if got := title(a, "http://site.test/"); got != "ann" {
		t.Fatal("not signed in:", got)
	}
	b, leaveB, err := r.Connect(ctx, "@b:x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := title(b, "http://site.test/"); got != "nobody" {
		t.Error("someone else's sign-in:", got)
	}
	// Looking something up: a browser that knows nobody, and doesn't last.
	look, leave, err := r.Search(ctx, "@a:x")
	if err != nil {
		t.Fatal(err)
	}
	if got := title(look, "http://site.test/?in=eve"); got != "nobody" {
		t.Error("a search began signed in:", got)
	}
	if got := title(look, "http://site.test/"); got != "eve" {
		t.Error("pages don't work in a search:", got)
	}
	if got := title(look, "http://"+r.of("@a:x").ip+":9222/json/version"); got != "" {
		t.Error("a search reached the person's own browser:", got)
	}
	leave()
	if look, leave, err = r.Search(ctx, "@a:x"); err != nil {
		t.Fatal(err)
	}
	if got := title(look, "http://site.test/"); got != "nobody" {
		t.Error("a search found what the one before left:", got)
	}
	leave()
	if got := title(a, "http://site.test/"); got != "ann" {
		t.Error("a search changed the person's own browser:", got)
	}
	// Showing an app: that's all there is, and it's called localhost.
	look, leave, err = r.Preview(ctx, "@a:x", "space", func(_ context.Context, _, address string) (net.Conn, error) {
		if address == "localhost:5173" {
			return net.Dial("tcp", site.Listener.Addr().String())
		}
		return nil, gate.Refusal("no")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := title(look, "http://localhost:5173/?in=app"); got != "nobody" {
		t.Error("the app isn't shown, or to someone signed in:", got)
	}
	if got := title(look, "http://site.test/"); got != "" {
		t.Error("the preview got out:", got)
	}
	// The same one for someone else who looks at it.
	too, leaveToo, err := r.Preview(ctx, "@a:x", "space", r.people["preview-"+nameOf("@a:x\nspace")].window)
	if err != nil {
		t.Fatal(err)
	}
	if got := title(too, "http://localhost:5173/"); got != "app" {
		t.Error("another browser:", got)
	}
	leaveToo()
	leave()
	shown := r.people["preview-"+nameOf("@a:x\nspace")]
	r.rest(shown, shown.era)
	if left, _ := dc.Networks(ctx, label); len(left) != 2 {
		t.Error("a search left a network behind:", left)
	}
	own := r.of("@a:x").own
	ip := r.of("@b:x").ip
	for _, address := range []string{"http://" + own + ":8080/", "http://127.0.0.1:9223/json/version", "http://localhost:9222/json/version", "http://" + ip + ":9222/json/version", "http://172.17.0.1/"} {
		if got := title(a, address); got != "" {
			t.Errorf("it reached %s: %q", address, got)
		}
	}
	// Past Chromium, with a shell in the browser's container: still nowhere to go.
	if conn, err := net.DialTimeout("tcp", own+":8080", 2*time.Second); err == nil {
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n")
		if line, _ := bufio.NewReader(conn).ReadString('\n'); line != "" {
			t.Error("the admin pages answer on a browser's network:", line)
		}
		conn.Close()
	}
	// Honeycomb's port is still open elsewhere.
	if resp, err := http.Get("http://127.0.0.1:8080/"); err != nil || resp.StatusCode != 200 {
		t.Error("the admin pages are closed to everyone:", err)
	}

	// Sign-ins are there the next time, and gone once they're deleted.
	if got := title(b, "http://site.test/?in=bob"); got != "nobody" {
		t.Error(got)
	}
	// Chromium writes cookies down every 30 seconds, and when it ends.
	leaveA()
	leaveB()
	r.StopAll(ctx)
	left, _ := os.ReadDir(local)
	if len(left) != 2 {
		t.Error("kept:", left)
	}
	for _, e := range left {
		if data, _ := os.ReadFile(filepath.Join(local, e.Name())); !strings.HasPrefix(string(data), "HCS1") || strings.Contains(string(data), "site.test") || strings.Contains(string(data), "SQLite") {
			t.Error("what a browser kept can be read from the disk:", e.Name())
		}
	}
	// As if Honeycomb started again: only who brought a key is still signed in.
	r = New(dc, func() string { return self }, local)
	r.Clean(ctx)
	r.out = out
	if b, leaveB, err = r.Connect(ctx, "@b:x", nil); err != nil {
		t.Fatal(err)
	}
	if got := title(b, "http://site.test/"); got != "nobody" {
		t.Error("a sign-in lasted without a key:", got)
	}
	leaveB()
	if a, leaveA, err = r.Connect(ctx, "@a:x", key); err != nil {
		t.Fatal(err)
	}
	if got := title(a, "http://site.test/"); got != "ann" {
		t.Error("the sign-in didn't last:", got)
	}
	leaveA()
	if err := r.Forget(ctx, "@a:x"); err != nil {
		t.Fatal(err)
	}
	if a, leaveA, err = r.Connect(ctx, "@a:x", key); err != nil {
		t.Fatal(err)
	}
	if got := title(a, "http://site.test/"); got != "nobody" {
		t.Error("the sign-in wasn't deleted:", got)
	}
	leaveA()
	// It notices one that died.
	dc.Remove(ctx, r.of("@a:x").container())
	if _, leaveA, err = r.Connect(ctx, "@a:x", key); err != nil {
		t.Error("didn't come back after it died:", err)
	} else {
		leaveA()
	}
	r.StopAll(ctx)
	if left, _ := dc.Networks(ctx, label); len(left) > 0 {
		t.Error("networks left behind:", left)
	}
}

// tab is just enough to open a page.
type tab struct {
	t       *testing.T
	ctx     context.Context
	line    *websocket.Conn
	n       int
	session string
}

func (b *tab) call(method string, params map[string]any) map[string]any {
	b.t.Helper()
	b.n++
	id := int(time.Now().UnixMilli()%1_000_000)*10 + b.n%10
	ask := map[string]any{"id": id, "method": method, "params": params}
	if b.session != "" {
		ask["sessionId"] = b.session
	}
	data, _ := json.Marshal(ask)
	if err := b.line.Write(b.ctx, websocket.MessageText, data); err != nil {
		b.t.Fatal(err)
	}
	for {
		_, data, err := b.line.Read(b.ctx)
		if err != nil {
			b.t.Fatal(err)
		}
		var said struct {
			ID     int
			Result map[string]any
			Error  any
		}
		if json.Unmarshal(data, &said); said.ID == id {
			if said.Error != nil {
				b.t.Fatal(errors.New(fmt.Sprint(said.Error)))
			}
			return said.Result
		}
	}
}

func (b *tab) open() {
	target := b.call("Target.createTarget", map[string]any{"url": "about:blank"})["targetId"]
	b.session = b.call("Target.attachToTarget", map[string]any{"targetId": target, "flatten": true})["sessionId"].(string)
}

func (b *tab) title(address string) string {
	b.call("Page.navigate", map[string]any{"url": address})
	time.Sleep(700 * time.Millisecond)
	got := b.call("Runtime.evaluate", map[string]any{"expression": "location.protocol.startsWith('http') ? document.title : ''", "returnByValue": true})
	title, _ := got["result"].(map[string]any)["value"].(string)
	return title
}
