package realip

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiddleware(t *testing.T) {
	const peer = "10.0.0.7:4321"
	cases := []struct {
		name   string
		header http.Header
		want   string
	}{
		{"address from the BFF", http.Header{"X-Real-Ip": {"203.0.113.5"}}, "203.0.113.5"},
		{"IPv6", http.Header{"X-Real-Ip": {"2001:db8::1"}}, "2001:db8::1"},
		{"IPv4 written as IPv6", http.Header{"X-Real-Ip": {"::ffff:203.0.113.5"}}, "203.0.113.5"},
		{"no header", http.Header{}, peer},
		{"not an address", http.Header{"X-Real-Ip": {"garbage"}}, peer},
		{"two values", http.Header{"X-Real-Ip": {"6.6.6.6", "203.0.113.5"}}, peer},
		{"True-Client-IP is ignored", http.Header{"True-Client-Ip": {"6.6.6.6"}}, peer},
		{"X-Forwarded-For is ignored", http.Header{"X-Forwarded-For": {"6.6.6.6, 203.0.113.5"}}, peer},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got string
			h := Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RemoteAddr }))
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = peer
			r.Header = c.header
			h.ServeHTTP(httptest.NewRecorder(), r)
			if got != c.want {
				t.Errorf("RemoteAddr = %q, want %q", got, c.want)
			}
		})
	}
}
