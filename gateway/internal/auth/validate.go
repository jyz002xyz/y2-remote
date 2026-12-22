package auth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidateDNSName checks that h is a lowercase DNS name (no port, IP address or wildcard).
// minLabels is the minimum number of labels (2 to require an FQDN).
func ValidateDNSName(h string, minLabels int) error {
	if len(h) == 0 || len(h) > 253 || net.ParseIP(h) != nil {
		return fmt.Errorf("%q is not a DNS name", h)
	}
	labels := strings.Split(h, ".")
	if len(labels) < minLabels {
		return fmt.Errorf("%q is not an FQDN", h)
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("%q is not a valid DNS name", h)
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("%q is not a valid DNS name (only lowercase letters, digits and hyphens; no port)", h)
			}
		}
	}
	return nil
}

// ValidateRPID checks the format of an RP ID: localhost, or a lowercase DNS name with at least two labels.
// The RP ID is also used in a file name, so nothing outside this format (slashes etc.) is accepted.
func ValidateRPID(rpID string) error {
	if rpID == "localhost" {
		return nil
	}
	if err := ValidateDNSName(rpID, 2); err != nil {
		return fmt.Errorf("RP ID: %w", err)
	}
	return nil
}

// Invisible reports whether r shows nothing itself but can change how the text around it looks: format characters
// (zero-width characters, bidirectional controls, tags) and the line and paragraph separators.
func Invisible(r rune) bool { return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }

// ValidateLabel checks a credential label (1 to 64 characters, no control or invisible characters).
func ValidateLabel(s string) error {
	if s == "" || utf8.RuneCountInString(s) > 64 || !utf8.ValidString(s) {
		return errors.New("label must be 1 to 64 characters")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return errors.New("label must not contain control characters")
		}
		if Invisible(r) {
			return errors.New("label must not contain invisible characters")
		}
	}
	return nil
}

// OriginParams holds the listener settings used to decide the allowed Origins.
type OriginParams struct {
	RPID       string
	ListenPort int
	Loopback   bool     // -listen is a loopback address
	TLS        bool     // the gateway itself listens with TLS
	AllowHosts []string // -allow-host (names without a port)
}

// AllowedOrigins decides which Origins are accepted for WebAuthn and signaling.
//
//   - RP ID localhost: http://localhost:<port> (https if listening with TLS). Only with a loopback listener
//   - otherwise: https://<name> for each -allow-host name.
//     In the serve setup (plain HTTP on loopback, TLS terminated by tailscale serve on 443) there is no port.
//     If the gateway itself listens with TLS, that port is used (https://<name>:<port> unless it is 443)
//
// It is an error (startup is refused) unless every Origin's host equals the RP ID or is a subdomain of it.
func AllowedOrigins(p OriginParams) ([]string, error) {
	if err := ValidateRPID(p.RPID); err != nil {
		return nil, err
	}
	var origins []string
	if p.RPID == "localhost" {
		if !p.Loopback {
			return nil, errors.New("RP ID localhost can only be used when listening on loopback")
		}
		scheme := "http"
		if p.TLS {
			scheme = "https"
		}
		origins = append(origins, fmt.Sprintf("%s://localhost:%d", scheme, p.ListenPort))
	} else {
		if len(p.AllowHosts) == 0 {
			return nil, fmt.Errorf("no -allow-host matches RP ID %q", p.RPID)
		}
		for _, h := range p.AllowHosts {
			o := "https://" + h
			if p.TLS && p.ListenPort != 443 {
				o = fmt.Sprintf("https://%s:%d", h, p.ListenPort)
			}
			origins = append(origins, o)
		}
	}
	for _, o := range origins {
		u, err := url.Parse(o)
		if err != nil {
			return nil, err
		}
		h := u.Hostname()
		if h != p.RPID && !strings.HasSuffix(h, "."+p.RPID) {
			return nil, fmt.Errorf("RP ID %q neither matches the host of allowed Origin %s nor is its parent domain", p.RPID, o)
		}
	}
	return origins, nil
}
