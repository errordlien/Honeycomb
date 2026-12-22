package checks

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

// pqGroups are the post-quantum key exchanges, each paired with a classical
// one so the connection is never weaker than before.
var pqGroups = map[tls.CurveID]bool{
	tls.X25519MLKEM768:     true,
	tls.SecP256r1MLKEM768:  true,
	tls.SecP384r1MLKEM1024: true,
}

// httpsAddrs lists every address apps reach the server on, as host:port.
func httpsAddrs(s settings.Settings) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return
		}
		port := u.Port()
		if port == "" {
			port = "443"
		}
		if addr := net.JoinHostPort(u.Hostname(), port); !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	add("https://" + strings.Split(s.ServerName, ":")[0])
	add(s.PublicBaseURL)
	if s.Auth.Enabled {
		add(s.Auth.PublicURL)
	}
	if s.Calls.Enabled && s.Calls.Host() != "" {
		add("https://" + s.Calls.Host())
	}
	if s.AI.Enabled {
		add("https://" + s.AI.Host())
	}
	return out
}

// pqCheck connects to each address offering what Nectar and current browsers
// offer, and reports whether the server picked a post-quantum key exchange.
// Without one everything still works, so it warns rather than fails.
func pqCheck(ctx context.Context, addrs []string, kind string, roots *x509.CertPool) Result {
	r := Result{Name: "Post-quantum connections"}
	details := make([]string, len(addrs))
	good := make([]bool, len(addrs))
	reached := make([]bool, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Go(func() {
			host := strings.TrimSuffix(addr, ":443")
			state, err := handshake(ctx, addr, roots)
			switch {
			case err != nil:
				details[i] = host + ": couldn't connect (" + err.Error() + ")"
				return
			case pqGroups[state.CurveID]:
				good[i] = true
				details[i] = host + ": yes (" + state.CurveID.String() + ")"
			case state.Version < tls.VersionTLS13:
				details[i] = host + ": no (" + tls.VersionName(state.Version) + "; it needs TLS 1.3)"
			default:
				details[i] = host + ": no (" + state.CurveID.String() + ")"
			}
			reached[i] = true
		})
	}
	wg.Wait()
	r.OK = len(addrs) > 0
	classical := false
	for i := range addrs {
		r.OK = r.OK && good[i]
		classical = classical || (reached[i] && !good[i])
	}
	r.Detail = strings.Join(details, "; ") + "."
	if r.OK {
		return r
	}
	r.Warn = true
	if classical {
		r.Fix = "Connections are still encrypted, but someone recording them now could decrypt them once large quantum computers exist. " + pqFix(kind)
	} else {
		r.Fix = "Fix the connection problems above first, then run the checks again."
	}
	return r
}

func pqFix(kind string) string {
	const front = " If a service such as Cloudflare sits in front of your proxy, it decides this instead."
	switch kind {
	case "caddy":
		return "Update Caddy to 2.10 or newer, and remove any curves line from your tls blocks." + front
	case "nginx":
		return "nginx needs OpenSSL 3.5 or newer (nginx -V shows which it has; the current official Docker images do) and TLSv1.3 in ssl_protocols. Remove any ssl_ecdh_curve line." + front
	case "traefik":
		return "Update Traefik to 3.5 or newer, and remove any curvePreferences or maxVersion from your TLS options." + front
	}
	return "Update your reverse proxy and allow TLS 1.3." + front
}

func handshake(ctx context.Context, addr string, roots *x509.CertPool) (tls.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Go's default key exchanges, with the post-quantum ones first.
	d := tls.Dialer{Config: &tls.Config{RootCAs: roots}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState(), nil
}
