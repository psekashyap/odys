// Command odys-local-tls-proxy is the loopback-only TLS front of a local
// replay: it issues a disposable test authority with one certificate per
// .test hostname, and terminates TLS on a loopback port, routing each
// hostname to one plain-HTTP loopback backend with the browser's Host
// intact and every forwarding header removed (internal/localtls).
//
//	odys-local-tls-proxy issue --out <dir> --host <name.test> [--host ...] [--validity 24h]
//	odys-local-tls-proxy serve --listen 127.0.0.1:8443 --cert-dir <dir> --route <name.test>=http://<loopback-ip>:<port> [--route ...]
//
// It is not a hosted deployment and does not make one: no public interface,
// no HSTS, no forwarded-header trust, certificates under .test only, the
// authority key never written. Hosted serving stays BLOCKED (D-7).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/localtls"
)

// banner is printed by issue so that no output of this tool can be read as
// production material.
const banner = "DISPOSABLE LOCAL TEST CA (NOT FOR PRODUCTION; loopback replay only; hosted deployment is BLOCKED, D-7)"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "odys-local-tls-proxy:", err)
		os.Exit(1)
	}
}

// multi collects a repeatable flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: odys-local-tls-proxy (issue|serve) ...")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	switch args[0] {
	case "issue":
		out := fs.String("out", "", "directory to create (absolute, outside any git checkout, 0700; or an empty 0700 directory of this user)")
		var hosts multi
		fs.Var(&hosts, "host", "hostname under .test to issue a certificate for (repeatable)")
		validity := fs.Duration("validity", localtls.DefaultValidity, "validity of the authority and every certificate (at most 168h)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *out == "" {
			return errors.New("--out is required")
		}
		if !filepath.IsAbs(*out) {
			return fmt.Errorf("--out %q must be an absolute path", *out)
		}
		if len(hosts) == 0 {
			return errors.New("--host is required (at least one hostname under .test)")
		}
		if *validity <= 0 || *validity > localtls.MaxValidity {
			return fmt.Errorf("--validity %v must be between 1s and %v", *validity, localtls.MaxValidity)
		}
		issued, err := localtls.Issue(localtls.IssueOptions{Hosts: hosts, Validity: *validity})
		if err != nil {
			return err
		}
		if err := issued.Write(*out); err != nil {
			return err
		}
		fmt.Fprintln(stdout, banner)
		fmt.Fprintf(stdout, "ca-sha256 %s\n", issued.Fingerprint)
		fmt.Fprintf(stdout, "ca-fingerprint-sha256 %s\n", issued.FingerprintColon())
		fmt.Fprintf(stdout, "ca-not-after %s\n", issued.NotAfter.UTC().Format(time.RFC3339))
		fmt.Fprintf(stdout, "ca-certificate %s\n", filepath.Join(*out, localtls.CAFile))
		for _, l := range issued.Leaves {
			fmt.Fprintf(stdout, "leaf %s %s\n", l.Host, filepath.Join(*out, l.Host+".pem"))
		}
		fmt.Fprintln(stdout, "ca-key discarded")

		return nil
	case "serve":
		listen := fs.String("listen", "", "loopback address to listen on, e.g. 127.0.0.1:8443 (a loopback IP literal only)")
		certDir := fs.String("cert-dir", "", "directory written by issue (absolute)")
		var routes multi
		fs.Var(&routes, "route", "<name.test>=http://<loopback-ip>[:port] (repeatable; one hostname is one backend)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *listen == "" || *certDir == "" {
			return errors.New("--listen and --cert-dir are required")
		}
		if !filepath.IsAbs(*certDir) {
			return fmt.Errorf("--cert-dir %q must be an absolute path", *certDir)
		}
		if len(routes) == 0 {
			return errors.New("--route is required (at least one <name.test>=http://<loopback-ip>:<port>)")
		}
		var rs []localtls.Route
		var hosts []string
		for _, s := range routes {
			r, err := localtls.ParseRoute(s)
			if err != nil {
				return err
			}
			rs = append(rs, r)
			hosts = append(hosts, r.Host)
		}
		if err := localtls.CheckRoutes(rs); err != nil {
			return err
		}
		certs, err := localtls.LoadCertificates(*certDir, hosts, time.Now())
		if err != nil {
			return err
		}
		ln, err := localtls.Listen(*listen)
		if err != nil {
			return err
		}
		logger := log.New(stderr, "", log.LstdFlags)
		c := localtls.Config{Routes: rs, Certificates: certs, ListenPort: localtls.Port(ln), Logf: logger.Printf}
		h, err := localtls.Handler(c)
		if err != nil {
			_ = ln.Close()
			return err
		}
		tc, err := localtls.TLSConfig(c)
		if err != nil {
			_ = ln.Close()
			return err
		}
		fmt.Fprintf(stdout, "listening https://%s hosts %s (loopback only; disposable test authority; not a hosted deployment)\n", ln.Addr(), strings.Join(hosts, ","))

		return localtls.Serve(ctx, localtls.NewServer(h, tc, logger.Printf), ln)
	default:
		return fmt.Errorf("unknown subcommand %q (issue|serve)", args[0])
	}
}
