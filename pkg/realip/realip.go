// Package realip carries the caller's address from the BFFs to the services behind them.
package realip

import (
	"net/http"
	"net/netip"
)

// Header holds the client address the BFF resolved (bff.ClientIP). The BFF overwrites it on every request, so a value
// sent by a browser never gets past the edge.
const Header = "X-Real-IP"

// Middleware sets r.RemoteAddr to the address in Header. It replaces chi's RealIP, which also believed True-Client-IP
// and the leftmost X-Forwarded-For entry, both of which the caller can write (GHSA-3fxj-6jh8-hvhx,
// GHSA-rjr7-jggh-pgcp). Without a valid address, or with more than one, RemoteAddr stays the socket peer.
//
// Only use it on services that nothing but a BFF can reach.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if values := r.Header.Values(Header); len(values) == 1 {
			if a, err := netip.ParseAddr(values[0]); err == nil {
				r.RemoteAddr = a.WithZone("").Unmap().String()
			}
		}
		next.ServeHTTP(w, r)
	})
}
