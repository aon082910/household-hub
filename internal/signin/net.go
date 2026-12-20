// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ForwardingHeaders are the headers that only a trusted proxy may set (S-NET-2).
var ForwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Real-IP", "Cf-Connecting-IP", "True-Client-IP"}

// Proxies is the TRUSTED_PROXIES list (S-NET-1). The zero value trusts nobody.
type Proxies struct{ prefixes []netip.Prefix }

// ParseProxies reads a comma list of IPs and CIDRs, for example "172.18.0.0/16, 10.0.0.2".
// Entries that do not parse are returned in bad so the app can log them.
func ParseProxies(list string) (p Proxies, bad []string) {
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if pf, err := netip.ParsePrefix(f); err == nil {
			p.prefixes = append(p.prefixes, pf.Masked())
			continue
		}
		if a, err := netip.ParseAddr(f); err == nil {
			a = a.Unmap()
			p.prefixes = append(p.prefixes, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		bad = append(bad, f)
	}
	return p, bad
}

// Trusted reports whether ip (text) is a trusted proxy.
func (p Proxies) Trusted(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, pf := range p.prefixes {
		if pf.Contains(a) {
			return true
		}
	}
	return false
}

// PeerIP returns the address of the connection's peer from r.RemoteAddr ("host:port" or bare host).
func PeerIP(remoteAddr string) string {
	h, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		h = remoteAddr
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().String() // S-NET-5
	}
	return h
}

// Client returns the client address and whether the request counts as local (S-NET-3, S-NET-4, S-NET-6).
func (p Proxies) Client(remoteAddr string, h http.Header) (client string, local bool) {
	peer := PeerIP(remoteAddr)
	if !p.Trusted(peer) {
		for _, name := range ForwardingHeaders {
			if h.Get(name) != "" {
				return peer, false // forwarded by something we do not trust: never local
			}
		}
		return peer, isPrivate(peer)
	}
	client = peer
	found := false // the walk reached an entry that is not a trusted proxy: the real client
	parts := strings.Split(h.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		a, err := netip.ParseAddr(ip)
		if err != nil {
			break // broken header: stop at the last good hop
		}
		client = a.Unmap().String()
		if !p.Trusted(client) {
			found = true
			break
		}
	}
	if !found {
		// S-NET-6 (1.0.2): a trusted proxy forwarded the request, but X-Forwarded-For is missing,
		// broken or names only trusted proxies, so the real client is unknown: never local.
		// A trusted peer with no forwarding header at all is the proxy's own request.
		for _, name := range ForwardingHeaders {
			if h.Get(name) != "" {
				return client, false
			}
		}
	}
	return client, isPrivate(client)
}

// MachineHeaders are the headers whose presence means a proxy may have forwarded the request (S-NET-7).
var MachineHeaders = append(append([]string{}, ForwardingHeaders...), "X-Forwarded-Host", "X-Forwarded-Proto", "Via")

// IsMachine reports whether the request comes from this machine (S-NET-7): a loopback peer and none of
// MachineHeaders, whatever TRUSTED_PROXIES says. Use it, never local, for "this machine may skip sign-in".
func IsMachine(remoteAddr string, h http.Header) bool {
	a, err := netip.ParseAddr(PeerIP(remoteAddr))
	if err != nil || !a.Unmap().IsLoopback() {
		return false
	}
	for _, name := range MachineHeaders {
		if len(h.Values(name)) > 0 {
			return false
		}
	}
	return true
}

// MachineOf is IsMachine for an *http.Request.
func MachineOf(r *http.Request) bool { return IsMachine(r.RemoteAddr, r.Header) }

// ClientOf is Client for an *http.Request.
func (p Proxies) ClientOf(r *http.Request) (string, bool) { return p.Client(r.RemoteAddr, r.Header) }

func isPrivate(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast()
}

// IsHTTPS reports whether the request came over HTTPS: TLS on the connection or
// X-Forwarded-Proto from a trusted proxy (S-SESS-2).
func (p Proxies) IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return p.Trusted(PeerIP(r.RemoteAddr)) && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// ProxyUser returns the username from the proxy sign-in header (S-PROXY-1). It is empty unless
// header is set and the peer is a trusted proxy. The app must still check that the user exists and is active.
func (p Proxies) ProxyUser(r *http.Request, header string) string {
	if header == "" || !p.Trusted(PeerIP(r.RemoteAddr)) {
		return ""
	}
	return strings.TrimSpace(r.Header.Get(header))
}
