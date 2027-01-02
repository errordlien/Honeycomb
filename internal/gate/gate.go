// Package gate is the only way out for something that may not reach everything:
// a proxy that connects to the public internet and nowhere else. What counts is
// the address that's really connected to, so a name that leads home gets
// nowhere. IPv4 only, because home networks often use public IPv6 addresses.
package gate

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

const (
	// atOnce connections for one gate.
	atOnce = 256
	idle   = 10 * time.Minute
)

var errPrivate = Refusal("This can only open sites on the public internet.")

// Refusal is why something may not be reached, for whoever asked to read.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// notPublic are the ranges netip doesn't know are special.
var notPublic = func() (all []netip.Prefix) {
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		all = append(all, netip.MustParsePrefix(p))
	}
	return all
}()

// Public is whether an address is on the public internet.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// Ports that websites use. Mail servers and the like are left alone.
var ports = []uint16{80, 443, 8080, 8443}

// Outside connects to the public internet.
var Outside = net.Dialer{Timeout: 20 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
	to, err := netip.ParseAddrPort(address)
	if err != nil || !Public(to.Addr()) || !slices.Contains(ports, to.Port()) {
		return errPrivate
	}
	return nil
}}

// Gate is one proxy.
type Gate struct {
	dial  func(ctx context.Context, network, address string) (net.Conn, error)
	plain *http.Transport
	open  chan struct{}
}

// New makes one that gets to a site with dial.
func New(dial func(ctx context.Context, network, address string) (net.Conn, error)) *Gate {
	over4 := func(ctx context.Context, _, address string) (net.Conn, error) { return dial(ctx, "tcp4", address) }
	return &Gate{dial: over4, open: make(chan struct{}, atOnce), plain: &http.Transport{DialContext: over4, ResponseHeaderTimeout: time.Minute, IdleConnTimeout: time.Minute, DisableCompression: true}}
}

// Serve answers on ln until that's closed.
func (g *Gate) Serve(ln net.Listener) {
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: idle, ErrorLog: log.New(io.Discard, "", 0)}
	srv.Serve(ln)
	srv.Close()
	g.plain.CloseIdleConnections()
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	var why Refusal
	if errors.As(err, &why) {
		http.Error(w, string(why), http.StatusForbidden)
		return
	}
	http.Error(w, "The site didn't answer.", http.StatusBadGateway)
}

func (g *Gate) tunnel(w http.ResponseWriter, r *http.Request) {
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
				later := time.Now().Add(idle)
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
