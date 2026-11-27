package readiness

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// ServiceURLResolver makes an entry service reachable and returns its base
// URL together with a release that ends that reachability (for example a
// port-forward). The caller owns the release and must call it once the URL is
// no longer needed; a resolver with nothing to release may return nil.
type ServiceURLResolver interface {
	Resolve(
		ctx context.Context,
		namespace string,
		entryService string,
	) (string, func(), error)
}

type HTTPProber struct {
	Client   *http.Client
	Resolver ServiceURLResolver
}

func (p HTTPProber) Probe(
	ctx context.Context,
	namespace string,
	entryService string,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"semantic probe context is required",
		)
	}

	if p.Client == nil {
		return fmt.Errorf(
			"semantic probe HTTP client is required",
		)
	}

	if p.Resolver == nil {
		return fmt.Errorf(
			"semantic probe service resolver is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"semantic probe canceled before service resolution: %w",
			err,
		)
	}

	rawBaseURL, release, err := p.Resolver.Resolve(
		ctx,
		namespace,
		entryService,
	)
	if err != nil {
		return fmt.Errorf(
			"resolve semantic probe entry service: %w",
			err,
		)
	}
	// One probe owns the reachability it resolved, and ends it on return.
	if release != nil {
		defer release()
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"semantic probe canceled during service resolution: %w",
			err,
		)
	}

	baseURL, err := safeSemanticBaseURL(
		rawBaseURL,
	)
	if err != nil {
		// Deliberately do not include rawBaseURL or the parser error.
		// A resolver must never be able to leak credentials/query values
		// through readiness error messages.
		return fmt.Errorf(
			"resolved semantic probe base URL is unsafe",
		)
	}

	workURL := *baseURL
	workURL.Path = "/work"
	workURL.RawPath = ""
	workURL.RawQuery = ""
	workURL.ForceQuery = false
	workURL.Fragment = ""

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		workURL.String(),
		nil,
	)
	if err != nil {
		return fmt.Errorf(
			"construct semantic /work request",
		)
	}

	// Never mutate the caller-owned client. Clone the value and disable
	// redirects so /work cannot silently qualify through /ready or another
	// endpoint.
	client := *p.Client

	client.CheckRedirect = func(
		_ *http.Request,
		_ []*http.Request,
	) error {
		return http.ErrUseLastResponse
	}

	response, err := client.Do(
		request,
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf(
				"semantic /work request canceled: %w",
				ctxErr,
			)
		}

		return fmt.Errorf(
			"execute semantic /work request: %w",
			err,
		)
	}

	defer response.Body.Close()

	_, drainErr := io.Copy(
		io.Discard,
		response.Body,
	)

	if drainErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf(
				"semantic /work response canceled: %w",
				ctxErr,
			)
		}

		return fmt.Errorf(
			"read semantic /work response body: %w",
			drainErr,
		)
	}

	if response.StatusCode < http.StatusOK ||
		response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf(
			"semantic /work returned HTTP status %d",
			response.StatusCode,
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"semantic /work completed after cancellation: %w",
			err,
		)
	}

	return nil
}

func safeSemanticBaseURL(
	raw string,
) (*url.URL, error) {
	if raw == "" {
		return nil, fmt.Errorf(
			"base URL is empty",
		)
	}

	parsed, err := url.Parse(
		raw,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"base URL cannot be parsed",
		)
	}

	if parsed.Scheme != "http" &&
		parsed.Scheme != "https" {
		return nil, fmt.Errorf(
			"unsupported URL scheme",
		)
	}

	if parsed.Host == "" {
		return nil, fmt.Errorf(
			"base URL host is required",
		)
	}

	if parsed.User != nil {
		return nil, fmt.Errorf(
			"base URL userinfo is forbidden",
		)
	}

	if parsed.Path != "" &&
		parsed.Path != "/" {
		return nil, fmt.Errorf(
			"base URL path is forbidden",
		)
	}

	if parsed.RawPath != "" {
		return nil, fmt.Errorf(
			"encoded base URL path is forbidden",
		)
	}

	if parsed.RawQuery != "" ||
		parsed.ForceQuery {
		return nil, fmt.Errorf(
			"base URL query is forbidden",
		)
	}

	if parsed.Fragment != "" {
		return nil, fmt.Errorf(
			"base URL fragment is forbidden",
		)
	}

	return parsed, nil
}
