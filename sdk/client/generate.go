package client

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"time"

	v1 "github.com/wyolet/relay/sdk/v1"
)

// Generate runs a non-streaming generation. OutputMode is forced to sync; the
// caller's request is not mutated.
func (c *Client) Generate(ctx context.Context, req *v1.Request) (*Response, error) {
	if c.syncTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.syncTimeout)
		defer cancel()
	}
	rep := c.startReport(ctx, time.Now(), false)
	resp, err := c.roundTrip(ctx, req, v1.OutputModeSync, rep)
	if err != nil {
		rep.failed(0, err)
		return nil, err
	}
	defer resp.body.Close()

	body, err := io.ReadAll(resp.body)
	if err != nil {
		rep.failed(resp.status, err)
		return nil, fmt.Errorf("%s: read body: %w", c.host(), err)
	}
	if resp.status/100 != 2 {
		rep.failed(resp.status, nil)
		return nil, c.refusal(resp, body)
	}
	wire, err := resp.reader.ParseResponse(body)
	if err != nil {
		rep.failed(resp.status, err)
		return nil, err
	}
	rep.succeeded(resp.status, wire)
	out := c.wrapResponse(wire)
	out.warnings = parseWarnings(resp.warnings)
	return out, nil
}

// GenerateStream runs a streaming generation. The returned *Stream yields
// canonical events until io.EOF; the caller must Close it. OutputMode is forced
// to stream.
func (c *Client) GenerateStream(ctx context.Context, req *v1.Request) (*Stream, error) {
	start := time.Now() // anchor for Timing() offsets, like relay's request-accept
	rep := c.startReport(ctx, start, true)
	resp, err := c.roundTrip(ctx, req, v1.OutputModeStream, rep)
	if err != nil {
		rep.failed(0, err)
		return nil, err
	}
	if resp.status/100 != 2 {
		body, _ := io.ReadAll(resp.body)
		_ = resp.body.Close()
		rep.failed(resp.status, nil)
		return nil, c.refusal(resp, body)
	}
	rep.streamStarted(resp.status)
	sc := bufio.NewScanner(resp.body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	sc.Split(v1.SplitSSEFrames)
	return c.wrapStream(&Stream{
		body:     resp.body,
		sc:       sc,
		toCanon:  resp.reader.NewToCanonicalStream(),
		start:    start,
		report:   rep,
		warnings: parseWarnings(resp.warnings),
	}), nil
}

// refusal is the error for resp, a non-2xx answer with the given body.
func (c *Client) refusal(resp *rtResponse, body []byte) *APIError {
	e := parseAPIError(c.host(), resp.status, body)
	e.Warnings = parseWarnings(resp.warnings)
	return e
}

func (c *Client) wrapResponse(r *v1.Response) *Response {
	out := &Response{Response: r}
	if len(c.target.binding.Pricing) > 0 {
		out.binding = c.target.binding
		out.priced = true
	}
	return out
}

func (c *Client) wrapStream(s *Stream) *Stream {
	if len(c.target.binding.Pricing) > 0 {
		s.binding = c.target.binding
		s.priced = true
	}
	return s
}

// roundTrip serializes the request (translator-owned) and hands the bytes
// to the transport. The caller's request is not mutated.
func (c *Client) roundTrip(ctx context.Context, req *v1.Request, mode string, rep *report) (*rtResponse, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if c.telemetry != nil {
		if err := c.telemetry.Err(); err != nil {
			return nil, err
		}
	}
	r := *req // shallow copy: don't mutate the caller's request
	r.OutputMode = mode
	r.RequestConfig = c.requestConfig(req.RequestConfig)
	if c.target.upstream != "" {
		if len(r.Model) == 0 {
			r.Model = v1.ModelRefs{c.target.upstream}
		} else {
			r.Model = append(v1.ModelRefs(nil), r.Model...)
			r.Model[0] = c.target.upstream
		}
	}
	body, reader, warnings, err := c.serializeRequest(&r)
	if err != nil {
		return nil, fmt.Errorf("relay client: serialize request: %w", err)
	}
	path := c.path
	if c.pathFn != nil {
		var model string
		if c.target.upstream != "" {
			model = c.target.upstream
		} else if len(req.Model) > 0 {
			model = req.Model[0]
		}
		path = c.pathFn(model, mode == v1.OutputModeStream)
	}
	rep.requestSent(req, r.Model)
	resp, err := c.transport.roundTrip(ctx, c, path, body)
	if err != nil {
		return nil, err
	}
	resp.reader = reader
	resp.warnings = append(resp.warnings, warnings...)
	return resp, nil
}

// requestConfig returns asked with the client's own async_tools where it names none. asked is not modified.
func (c *Client) requestConfig(asked *v1.RequestConfig) *v1.RequestConfig {
	if c.asyncTools == "" {
		return asked
	}
	var config v1.RequestConfig
	if asked != nil {
		config = *asked
	}
	var translation v1.TranslationConfig
	if config.Translation != nil {
		translation = *config.Translation
	}
	if translation.AsyncTools != "" {
		return asked
	}
	translation.AsyncTools = c.asyncTools
	config.Translation = &translation
	return &config
}

// host returns the authority of the client's base URL, used to attribute
// errors to the upstream actually dialed. Falls back to the raw base URL
// when it doesn't parse.
func (c *Client) host() string {
	if u, err := url.Parse(c.baseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return c.baseURL
}
