package localtls

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// Suffix is the only domain the local front issues certificates for and
// routes: .test is reserved (RFC 6761), is never delegated in the public
// DNS and, unlike .localhost, is not treated by browsers as trustworthy
// over plain http, so what the browser shows is real TLS to a name an
// operator mapped to loopback deliberately.
const Suffix = ".test"

// ErrHost is the refusal for any hostname the front does not serve.
var ErrHost = errors.New("localtls: hostname must be a lowercase fully qualified DNS name under .test")

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckHost refuses everything but a lowercase DNS name of at least two
// labels ending in .test, with no trailing dot, no IP literal and no label
// outside [a-z0-9-].
func CheckHost(h string) error {
	bad := func(why string) error { return fmt.Errorf("%w: %q: %s", ErrHost, h, why) }
	switch {
	case h == "":
		return bad("empty")
	case len(h) > 253:
		return bad("longer than 253 bytes")
	case strings.HasSuffix(h, "."):
		return bad("trailing dot")
	case net.ParseIP(h) != nil || strings.ContainsAny(h, "[]:%"):
		return bad("IP literal")
	case h != strings.ToLower(h):
		return bad("not lowercase")
	case !strings.HasSuffix(h, Suffix):
		return bad("not under " + Suffix)
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return bad("not fully qualified")
	}
	for _, l := range labels {
		if !dnsLabel.MatchString(l) {
			return bad("label " + fmt.Sprintf("%q", l) + " is not a DNS label")
		}
	}

	return nil
}
