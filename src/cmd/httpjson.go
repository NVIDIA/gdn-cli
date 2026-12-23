// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const retryMaxAttempts = 10

// jsonRequest is one JSON-over-HTTP call: which client sends it, where, what
// body goes out, and where the response is decoded. Bundled into a struct
// because it is passed down through the retry loop into each attempt.
type jsonRequest struct {
	hc     *http.Client
	apiKey string
	method string
	url    string
	in     any
	out    any
}

// httpJSON is shared HTTP transport for NGC and GDN clients.
func httpJSON(ctx context.Context, hc *http.Client, apiKey, method, url string, in, out any) error {
	r := jsonRequest{hc: hc, apiKey: apiKey, method: method, url: url, in: in, out: out}
	return httpJSONRetry(ctx, r, retryPolicy{})
}

type retryLogger func(format string, args ...any)

// retryPolicy carries the cross-request concerns of httpJSONRetry: where to
// report retries, and the shared throttle that reacts to server pushback. The
// zero value logs nothing and applies no throttling.
//
// noReplay is for a request that is not safe to send twice, such as one that
// creates or extends a resource without an idempotency key. It is retried only
// on 429, the rate-limit answer that turns a request away; a 502, a 503 or a
// network error may come after the server has acted, so it is returned.
type retryPolicy struct {
	log      retryLogger
	throttle *apiThrottle
	noReplay bool
}

// httpJSONRetry calls httpJSON with exponential backoff on 429/502/503. Backoff
// alone only slows the one request that failed, so 429s and 503s also feed the
// shared throttle, which paces every other worker.
func httpJSONRetry(ctx context.Context, r jsonRequest, p retryPolicy) error {
	var bodyBytes []byte
	if r.in != nil {
		var err error
		bodyBytes, err = json.Marshal(r.in)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
	}

	for attempt := 0; ; attempt++ {
		if err := p.throttle.wait(ctx); err != nil {
			return err
		}
		res := r.attempt(ctx, bodyBytes, p)
		// Out of attempts is the same as a settled answer: hand back whatever
		// the last one failed with rather than sleeping and trying again.
		if res.settled || attempt >= retryMaxAttempts-1 || (p.noReplay && !isTooManyRequests(res.err)) {
			return res.err
		}
		if err := waitRetry(ctx, attempt, res.retryAfter, p.log, res.logFormat, res.logArgs...); err != nil {
			return err
		}
	}
}

// attemptResult is what one attempt decided. settled means stop and return err
// (nil on success); otherwise the caller may retry after retryAfter, reporting
// logFormat/logArgs as the reason.
type attemptResult struct {
	settled    bool
	err        error
	retryAfter time.Duration
	logFormat  string
	logArgs    []any
}

// attempt makes one request and classifies the outcome. It never sleeps; the
// backoff belongs to the caller's loop, which owns the attempt count.
func (r jsonRequest) attempt(ctx context.Context, bodyBytes []byte, p retryPolicy) attemptResult {
	var body io.Reader
	if bodyBytes != nil {
		body = bytes.NewReader(bodyBytes)
	}
	req, err := newRequest(ctx, r.method, r.url, body)
	if err != nil {
		return attemptResult{settled: true, err: err}
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Accept", "application/json")
	if r.in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := r.hc.Do(req)
	if err != nil {
		// A cancelled context will not be any healthier next attempt.
		if ctx.Err() != nil {
			return attemptResult{settled: true, err: err}
		}
		return attemptResult{err: err, logFormat: "%s %s: %v", logArgs: []any{r.method, r.url, err}}
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	switch {
	case isPushbackStatus(resp.StatusCode):
		p.throttle.pushback(retryAfter)
	case !isRetryableStatus(resp.StatusCode):
		// Any definitive answer, 409 included, is evidence the server is not
		// overloaded. See apiThrottle.served.
		p.throttle.served()
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return attemptResult{settled: true, err: r.decode(raw)}
	}

	statusErr := &httpStatusError{
		Method: r.method,
		URL:    r.url,
		Status: resp.Status,
		Code:   resp.StatusCode,
		Body:   strings.TrimSpace(string(raw)),
	}
	if !isRetryableStatus(resp.StatusCode) || isFinalProblem(statusErr) {
		return attemptResult{settled: true, err: statusErr}
	}
	return attemptResult{err: statusErr, retryAfter: retryAfter, logFormat: "%s", logArgs: []any{statusErr}}
}

// httpStatusError is a non-2xx answer from a JSON API call. Body holds the
// response body, which is a problem+json document for GDN errors.
type httpStatusError struct {
	Method string
	URL    string
	Status string
	Code   int
	Body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%s %s -> %s: %s", e.Method, e.URL, e.Status, e.Body)
}

// problemDetails is the part of a problem+json body that the CLI reads.
type problemDetails struct {
	Type      string `json:"type"`
	Detail    string `json:"detail"`
	RequestID string `json:"requestId"`
}

// problem decodes the body as problem+json. A body that is not one gives the
// zero value.
func (e *httpStatusError) problem() problemDetails {
	var p problemDetails
	if json.Unmarshal([]byte(e.Body), &p) != nil {
		return problemDetails{}
	}
	return p
}

// problemType returns the "type" member of a problem+json body, or "" when the
// body is not one.
func (e *httpStatusError) problemType() string {
	return e.problem().Type
}

// isReservationCheckUnavailable reports whether the answer is the 503 that
// Delete Application returns when GDN cannot reach CRS.
func (e *httpStatusError) isReservationCheckUnavailable() bool {
	return e.Code == http.StatusServiceUnavailable && e.problemType() == problemReservationCheckUnavailable
}

// isFinalProblem reports whether a retryable status carries an answer that
// retrying cannot change within one command.
func isFinalProblem(err *httpStatusError) bool {
	return err.isReservationCheckUnavailable()
}

// decode unmarshals a successful response body, if the caller wanted one.
func (r jsonRequest) decode(raw []byte) error {
	if r.out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, r.out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func waitRetry(ctx context.Context, attempt int, retryAfter time.Duration, log retryLogger, format string, args ...any) error {
	delay := retryDelay(attempt, retryAfter)
	if log != nil {
		log(format+" — retrying in %s (attempt %d/%d)", append(args, delay, attempt+1, retryMaxAttempts)...)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

// isTooManyRequests reports whether err is a 429 answer.
func isTooManyRequests(err error) bool {
	var statusErr *httpStatusError
	return errors.As(err, &statusErr) && statusErr.Code == http.StatusTooManyRequests
}

func isRetryableStatus(code int) bool {
	return code == 429 || code == 502 || code == 503
}

// isPushbackStatus reports whether a status means "you are sending too much",
// as opposed to a one-off server fault. 502 is excluded: a bad gateway says
// nothing about our request rate, so throttling every worker over one would be
// an overreaction.
func isPushbackStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable
}

// parseRetryAfter handles both forms RFC 9110 allows: delay-seconds and an
// HTTP-date. Ignoring the date form would silently discard the server's own
// guidance and fall back to guessing with exponential backoff.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(v); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

func retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	d := time.Second << min(attempt, 6)
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(d / 4)))
	return d + jitter
}

// isConflict is true for 409 / already-exists (treated as success).
func isConflict(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "409") || strings.Contains(s, "conflict") || strings.Contains(s, "already exists")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
