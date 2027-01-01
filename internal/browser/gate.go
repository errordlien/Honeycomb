package browser

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"
)

// The gate is the only way out of a browser's network: a proxy that connects to
// the public internet and nowhere else. What counts is the address that's
// really connected to, so a name that leads home gets nowhere. IPv4 only,
// because home networks often use public IPv6 addresses.

const (
	gatePort = "3128"
	// gateAtOnce connections for one browser.
	gateAtOnce = 256
	gateIdle   = 10 * time.Minute
)

var errPrivate = errors.New("that address isn't on the public internet")

// notPublic are the ranges netip doesn't know are special.
var notPublic = func() (all []netip.Prefix) {
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		all = append(all, netip.MustParsePrefix(p))
	}
	return all
}()

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// Ports that websites use. Mail servers and the like are left alone.
var gatePorts = []uint16{80, 443, 8080, 8443}

var outside = net.Dialer{Timeout: 20 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
	to, err := netip.ParseAddrPort(address)
	if err != nil || !public(to.Addr()) || !slices.Contains(gatePorts, to.Port()) {
		return errPrivate
	}
	return nil
}}

type gate struct {
	dial  func(ctx context.Context, network, address string) (net.Conn, error)
	plain *http.Transport
	open  chan struct{}
}

func newGate(dial func(ctx context.Context, network, address string) (net.Conn, error)) *gate {
	over4 := func(ctx context.Context, _, address string) (net.Conn, error) { return dial(ctx, "tcp4", address) }
	return &gate{dial: over4, open: make(chan struct{}, gateAtOnce), plain: &http.Transport{DialContext: over4, ResponseHeaderTimeout: time.Minute, IdleConnTimeout: time.Minute, DisableCompression: true}}
}

// serve answers the browser on ln until that's closed.
func (g *gate) serve(ln net.Listener) {
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: gateIdle, ErrorLog: log.New(io.Discard, "", 0)}
	srv.Serve(ln)
	srv.Close()
	g.plain.CloseIdleConnections()
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case g.open <- struct{}{}:
		defer func() { <-g.open }()
	default:
		http.Error(w, "Too many connections at once.", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodConnect {
		g.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "That isn't an address this can open.", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		out.Header.Del(h)
	}
	resp, err := g.plain.RoundTrip(out)
	if err != nil {
		refuse(w, err)
		return
	}
	defer resp.Body.Close()
	for name, values := range resp.Header {
		if name != "Connection" && name != "Keep-Alive" && name != "Transfer-Encoding" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(resp.StatusCode)
	conn := http.NewResponseController(w)
	part := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(part)
		if n > 0 {
			if _, err := w.Write(part[:n]); err != nil {
				return
			}
			conn.Flush() // some pages send news over one long answer
		}
		if err != nil {
			return
		}
	}
}

func refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errPrivate) {
		http.Error(w, "The browser on this server can only open sites on the public internet.", http.StatusForbidden)
		return
	}
	http.Error(w, "The site didn't answer.", http.StatusBadGateway)
}

func (g *gate) tunnel(w http.ResponseWriter, r *http.Request) {
	out, err := g.dial(r.Context(), "tcp4", r.Host)
	if err != nil {
		refuse(w, err)
		return
	}
	defer out.Close()
	in, early, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer in.Close()
	in.SetDeadline(time.Time{})
	if _, err := in.Write([]byte("HTTP/1.1 200 OK\r\n\r\n")); err != nil {
		return
	}
	var both sync.WaitGroup
	pour := func(to net.Conn, from io.Reader, source net.Conn) {
		defer both.Done()
		part := make([]byte, 32<<10)
		for {
			// Either direction moving counts.
			n, err := from.Read(part)
			if n > 0 {
				later := time.Now().Add(gateIdle)
				to.SetDeadline(later)
				source.SetDeadline(later)
				if _, err := to.Write(part[:n]); err != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		if half, ok := to.(interface{ CloseWrite() error }); ok {
			half.CloseWrite()
		} else {
			to.Close()
		}
	}
	both.Add(2)
	go pour(out, early, in)
	go pour(in, out, out)
	both.Wait()
}
