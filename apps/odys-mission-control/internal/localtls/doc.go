// Package localtls is the loopback-only TLS front of a local replay: a
// one-shot disposable test certificate authority and a TLS-terminating
// reverse proxy that routes one hostname to one plain-HTTP loopback
// backend. It gives a browser real HTTPS transport to the two ODYS servers
// (whose signed deployment pins https origins) without touching the
// servers' release verification or Host policy.
//
// What it is not: a hosted deployment. It listens on a loopback IP only,
// issues certificates for names under the reserved .test domain only, never
// writes its CA key, adds no HSTS, trusts no forwarded header and forwards
// none, and does not close the loopback trust boundary (a local process can
// still reach the plain backends). The hosted topology (D-7) stays BLOCKED
// pending its own assessment; docs/HOSTED-TOPOLOGY-DESIGN.md.
//
// The package depends on the standard library only.
package localtls
