package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxPrometheusRangeResponseBytes bounds ONE Prometheus response body: the
// memory any single read may take. It is not a bound on the window's
// metrics: a window whose response would exceed it is read in time chunks
// (prometheusRangeReadContract, D6-PR-01), and a body over it is detected
// and refused, never truncated.
const maxPrometheusRangeResponseBytes = 8 << 20

type prometheusRangeRequest struct {
	Query string

	Start time.Time
	End   time.Time

	Step time.Duration
}

type prometheusRangeQuerier interface {
	QueryRange(
		ctx context.Context,
		request prometheusRangeRequest,
	) ([]episodeTelemetrySeries, error)
}

type prometheusRangeClient struct {
	baseURL string
	client  *http.Client
}

type prometheusMatrixResponse struct {
	Status string `json:"status"`

	Data struct {
		ResultType string `json:"resultType"`

		Result []struct {
			Metric map[string]string `json:"metric"`

			Values [][]json.RawMessage `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// QueryRange reads the whole range through the bounded chunked contract
// and returns only the merged series.
func (c prometheusRangeClient) QueryRange(
	ctx context.Context,
	request prometheusRangeRequest,
) ([]episodeTelemetrySeries, error) {
	series, _, err := c.QueryRangeWithStats(ctx, request)

	return series, err
}

// queryRangeOnce issues one query_range request and decodes it. A body
// larger than maxPrometheusRangeResponseBytes returns
// errPrometheusChunkTooLarge; every sample must lie inside the request.
func (c prometheusRangeClient) queryRangeOnce(
	ctx context.Context,
	request prometheusRangeRequest,
) ([]episodeTelemetrySeries, int64, error) {
	if ctx == nil {
		return nil, 0, fmt.Errorf(
			"Prometheus query context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return nil, 0, fmt.Errorf(
			"Prometheus query canceled before request",
		)
	}

	if c.client == nil {
		return nil, 0, fmt.Errorf(
			"Prometheus HTTP client is required",
		)
	}

	if strings.TrimSpace(c.baseURL) !=
		c.baseURL ||
		c.baseURL == "" {

		return nil, 0, fmt.Errorf(
			"Prometheus base URL is invalid",
		)
	}

	if strings.TrimSpace(request.Query) !=
		request.Query ||
		request.Query == "" {

		return nil, 0, fmt.Errorf(
			"Prometheus range query is required",
		)
	}

	if request.Start.IsZero() ||
		request.End.IsZero() {

		return nil, 0, fmt.Errorf(
			"Prometheus range bounds are required",
		)
	}

	if request.End.Before(
		request.Start,
	) {
		return nil, 0, fmt.Errorf(
			"Prometheus range end precedes start",
		)
	}

	if request.Step <= 0 {
		return nil, 0, fmt.Errorf(
			"Prometheus range step must be positive",
		)
	}

	endpoint, err := url.Parse(
		c.baseURL,
	)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"parse Prometheus base URL",
		)
	}

	if endpoint.Scheme != "http" &&
		endpoint.Scheme != "https" {

		return nil, 0, fmt.Errorf(
			"Prometheus base URL scheme is invalid",
		)
	}

	if endpoint.Host == "" {
		return nil, 0, fmt.Errorf(
			"Prometheus base URL host is required",
		)
	}

	if endpoint.RawQuery != "" ||
		endpoint.Fragment != "" {

		return nil, 0, fmt.Errorf(
			"Prometheus base URL must not contain query or fragment",
		)
	}

	endpoint.Path =
		strings.TrimRight(
			endpoint.Path,
			"/",
		) +
			"/api/v1/query_range"

	values := endpoint.Query()

	values.Set(
		"query",
		request.Query,
	)

	values.Set(
		"start",
		request.Start.
			UTC().
			Format(
				time.RFC3339Nano,
			),
	)

	values.Set(
		"end",
		request.End.
			UTC().
			Format(
				time.RFC3339Nano,
			),
	)

	values.Set(
		"step",
		strconv.FormatFloat(
			request.Step.Seconds(),
			'f',
			-1,
			64,
		),
	)

	endpoint.RawQuery =
		values.Encode()

	httpRequest, err :=
		http.NewRequestWithContext(
			ctx,
			http.MethodGet,
			endpoint.String(),
			nil,
		)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"construct Prometheus range request",
		)
	}

	response, err :=
		c.client.Do(
			httpRequest,
		)
	if err != nil {
		// Do not pass transport details across this boundary.
		return nil, 0, fmt.Errorf(
			"Prometheus range request failed",
		)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	if response.StatusCode <
		http.StatusOK ||
		response.StatusCode >=
			http.StatusMultipleChoices {

		return nil, 0, fmt.Errorf(
			"Prometheus range request returned status %d",
			response.StatusCode,
		)
	}

	// Read one byte past the bound: a larger body is detected, never
	// silently truncated into a decode error (D6-PR-01).
	raw, err := io.ReadAll(
		io.LimitReader(
			response.Body,
			maxPrometheusRangeResponseBytes+1,
		),
	)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"read Prometheus range response",
		)
	}
	if int64(len(raw)) > maxPrometheusRangeResponseBytes {
		return nil, int64(len(raw)), errPrometheusChunkTooLarge
	}

	decoder :=
		json.NewDecoder(
			bytes.NewReader(raw),
		)

	var envelope prometheusMatrixResponse

	if err := decoder.Decode(
		&envelope,
	); err != nil {
		return nil, 0, fmt.Errorf(
			"decode Prometheus range response",
		)
	}

	var trailing any

	if err := decoder.Decode(
		&trailing,
	); err != io.EOF {
		return nil, 0, fmt.Errorf(
			"Prometheus range response contains trailing JSON",
		)
	}

	if envelope.Status !=
		"success" {

		return nil, 0, fmt.Errorf(
			"Prometheus range response was not successful",
		)
	}

	if envelope.Data.ResultType !=
		"matrix" {

		return nil, 0, fmt.Errorf(
			"Prometheus range result type must be matrix",
		)
	}

	series := make(
		[]episodeTelemetrySeries,
		0,
		len(envelope.Data.Result),
	)

	for _, result := range envelope.Data.Result {

		labels := make(
			map[string]string,
			len(result.Metric),
		)

		for name, value := range result.Metric {

			labels[name] = value
		}

		samples := make(
			[]episodeTelemetrySample,
			0,
			len(result.Values),
		)

		for _, rawSample := range result.Values {

			if len(rawSample) != 2 {
				return nil, 0, fmt.Errorf(
					"Prometheus range sample must contain timestamp and value",
				)
			}

			timestamp, err :=
				parsePrometheusTimestamp(
					rawSample[0],
				)
			if err != nil {
				return nil, 0, err
			}
			if !prometheusTimestampWithin(timestamp, request.Start, request.End) {
				return nil, 0, fmt.Errorf(
					"Prometheus range sample lies outside the requested range",
				)
			}

			value, err :=
				parsePrometheusValue(
					rawSample[1],
				)
			if err != nil {
				return nil, 0, err
			}

			samples = append(
				samples,
				episodeTelemetrySample{
					Timestamp: timestamp,
					Value:     value,
				},
			)
		}

		series = append(
			series,
			episodeTelemetrySeries{
				Labels:  labels,
				Samples: samples,
			},
		)
	}

	return series, int64(len(raw)), nil
}

func parsePrometheusTimestamp(
	raw json.RawMessage,
) (string, error) {
	value :=
		strings.TrimSpace(
			string(raw),
		)

	if value == "" ||
		strings.HasPrefix(
			value,
			`"`,
		) {

		return "", fmt.Errorf(
			"Prometheus sample timestamp is invalid",
		)
	}

	if err :=
		validateFiniteNumericString(
			value,
		); err != nil {

		return "", fmt.Errorf(
			"Prometheus sample timestamp is invalid",
		)
	}

	// Preserve the exact JSON number lexical representation.
	return value, nil
}

func parsePrometheusValue(
	raw json.RawMessage,
) (string, error) {
	var value string

	if err := json.Unmarshal(
		raw,
		&value,
	); err != nil {
		return "", fmt.Errorf(
			"Prometheus sample value must be a string",
		)
	}

	if err :=
		validateFiniteNumericString(
			value,
		); err != nil {

		return "", fmt.Errorf(
			"Prometheus sample value is invalid",
		)
	}

	// Preserve the exact raw Prometheus value string.
	return value, nil
}

func validateFiniteNumericString(
	value string,
) error {
	if value == "" ||
		strings.TrimSpace(value) !=
			value {

		return fmt.Errorf(
			"numeric value is invalid",
		)
	}

	number, err :=
		strconv.ParseFloat(
			value,
			64,
		)
	if err != nil {
		return fmt.Errorf(
			"numeric value is invalid",
		)
	}

	if math.IsNaN(number) ||
		math.IsInf(number, 0) {

		return fmt.Errorf(
			"numeric value must be finite",
		)
	}

	return nil
}
