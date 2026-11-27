package release

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CredentialHost checks that origin is a canonical public origin and returns
// the host a browser scopes cookies to (cookies ignore ports). Canonical
// means: https, a lowercase DNS name or canonical IP literal (IPv6 in
// brackets), no trailing dot, an explicit port only when it is not 443, and
// no userinfo, path, query or fragment. A non-canonical spelling is refused
// rather than normalized, so the signed and the configured origin can be
// compared byte for byte.
func CredentialHost(origin string) (string, error) {
	bad := func(why string) (string, error) { return "", Refuse(CodeOrigin, "%q: %s", origin, why) }
	u, err := url.Parse(origin)
	if err != nil {
		return bad("not a URL")
	}
	switch {
	case u.Scheme != "https":
		return bad("scheme must be https")
	case u.User != nil:
		return bad("userinfo")
	case u.Opaque != "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		return bad("path, query or fragment")
	}
	host, port := u.Hostname(), u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port || n == 443 {
			return bad("port must be omitted for 443, otherwise canonical decimal 1-65535")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		want := ip.String()
		if ip.To4() == nil {
			want = "[" + want + "]"
		}
		if u.Host != want && u.Host != want+":"+port {
			return bad("IP literal is not in canonical form")
		}
		return ip.String(), nil
	}
	if strings.ContainsAny(u.Host, "[]%") {
		return bad("bracketed or zoned host that is not an IPv6 literal")
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 {
		return bad("host must be a fully qualified DNS name")
	}
	for _, l := range labels {
		if !dnsLabel.MatchString(l) {
			return bad("host is not a lowercase DNS name (no trailing dot)")
		}
	}
	if _, err := strconv.Atoi(labels[len(labels)-1]); err == nil {
		return bad("numeric top-level label (non-canonical IP form)")
	}

	return host, nil
}

// Origins are the public origins of one deployment's two servers.
type Origins struct {
	Brain     string `json:"brain"`
	Evaluator string `json:"evaluator"`
}

// Check refuses non-canonical origins and two servers sharing a credential
// host: the evaluator's session cookie would then reach the Brain server.
func (o Origins) Check() error {
	bh, err := CredentialHost(o.Brain)
	if err != nil {
		return err
	}
	eh, err := CredentialHost(o.Evaluator)
	if err != nil {
		return err
	}
	if bh == eh {
		return Refuse(CodeOrigin, "the Brain and evaluator origins share the credential host %q (cookies ignore ports)", bh)
	}

	return nil
}
