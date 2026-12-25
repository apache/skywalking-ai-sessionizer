// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package otlp

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	grpcgzip "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Throttled is a receiver asking the sender to slow down: 429 over HTTP,
// with the Retry-After it gives when it gives one, or ResourceExhausted
// over gRPC. A pass stops at it and leaves the rest for the next pass.
type Throttled struct {
	After  time.Duration
	Detail string
}

func (t *Throttled) Error() string {
	if t.After > 0 {
		return fmt.Sprintf("otlp: the receiver asked to slow down, retry after %s: %s", t.After, t.Detail)
	}
	return "otlp: the receiver asked to slow down: " + t.Detail
}

// The two transports OTLP defines for logs. Both carry the same request;
// only the connection differs. gRPC is the default: one long-lived HTTP/2
// connection carries every request of a pass, and the OAP's gRPC port
// accepts 50 MB a request where its HTTP port accepts 10 MiB.
const (
	ProtocolGRPC = "grpc"
	ProtocolHTTP = "http"
)

// How a request's bytes travel. OTLP defines both and leaves the default to
// each exporter; none is the default of asz. A landed file is sent as text,
// and text is most of a request: in a measured sample of 324 landed files,
// 284 MB, gzip left 31% of the bytes.
const (
	CompressionNone = "none"
	CompressionGzip = "gzip"
)

// Client delivers logs requests to one receiver.
type Client interface {
	// Export sends one request and returns how many records the receiver
	// rejected, or an error when it refused the request. A partial success
	// is a success the protocol says not to retry: the request was taken,
	// and the rejected count is reported, not resent.
	Export(req *collogspb.ExportLogsServiceRequest) (int64, error)
	// ExportMetrics sends one request, with the same rules, counting data
	// points.
	ExportMetrics(req *collmetricspb.ExportMetricsServiceRequest) (int64, error)
	// Sent is how many bytes of requests went out since the client was
	// opened, as they travelled: after compression, and without the framing
	// and headers of the transport. A request that never reached a
	// connection adds nothing.
	Sent() int64
	Close() error
}

// Options describes the receiver.
type Options struct {
	// Protocol is grpc or http. Empty means grpc.
	Protocol string
	// Endpoint is host:port for grpc, such as 127.0.0.1:11800, and the
	// receiver's base URL for http, such as http://127.0.0.1:12800, to
	// which /v1/logs is appended.
	Endpoint string
	// Headers travel with every request, as gRPC metadata or as HTTP
	// headers: an authorization token, for example.
	Headers map[string]string
	// TLS makes the gRPC connection a TLS one, verified against the
	// system's roots. Over HTTP the scheme of the endpoint decides.
	TLS bool
	// Timeout bounds one request. The default is 60 seconds.
	Timeout time.Duration
	// Compression is none or gzip. Empty means none.
	Compression string
}

// NewClient opens a client for the transport the options name. A gRPC
// client connects on the first request, so an unreachable receiver is
// reported by Export, not here.
func NewClient(o Options) (Client, error) {
	if o.Endpoint == "" {
		return nil, errors.New("otlp: no endpoint")
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	switch o.Compression {
	case "", CompressionNone, CompressionGzip:
	default:
		return nil, fmt.Errorf("otlp: unknown compression %q, want none or gzip", o.Compression)
	}
	switch o.Protocol {
	case ProtocolGRPC, "":
		return newGRPC(o)
	case ProtocolHTTP:
		return newHTTP(o)
	}
	return nil, fmt.Errorf("otlp: unknown protocol %q, want grpc or http", o.Protocol)
}

// grpcClient calls the OTLP logs service. OTLP defines Export as a unary
// call, so a pass is a sequence of calls on one connection; there is no
// streaming call to use.
type grpcClient struct {
	conn    *grpc.ClientConn
	logs    collogspb.LogsServiceClient
	metrics collmetricspb.MetricsServiceClient
	headers map[string]string
	timeout time.Duration
	sent    *sentBytes
}

// sentBytes counts the messages a gRPC connection sends. Only gRPC knows the
// size of a message it compressed, and it tells a stats handler.
type sentBytes struct{ n atomic.Int64 }

func (*sentBytes) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context { return ctx }
func (*sentBytes) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}
func (*sentBytes) HandleConn(context.Context, stats.ConnStats) {}
func (s *sentBytes) HandleRPC(_ context.Context, st stats.RPCStats) {
	if out, ok := st.(*stats.OutPayload); ok {
		s.n.Add(int64(out.CompressedLength))
	}
}

func newGRPC(o Options) (Client, error) {
	if strings.Contains(o.Endpoint, "://") {
		return nil, fmt.Errorf("otlp: a grpc endpoint is host:port, not a URL: %s", o.Endpoint)
	}
	creds := insecure.NewCredentials()
	if o.TLS {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	sent := &sentBytes{}
	dial := []grpc.DialOption{grpc.WithTransportCredentials(creds), grpc.WithUserAgent("asz"), grpc.WithStatsHandler(sent)}
	if o.Compression == CompressionGzip {
		// The compressor is gRPC's own, and the call names its encoding. A
		// server without a gzip decompressor answers Unimplemented: a Go one
		// has to import grpc's encoding/gzip package.
		dial = append(dial, grpc.WithDefaultCallOptions(grpc.UseCompressor(grpcgzip.Name)))
	}
	conn, err := grpc.NewClient(o.Endpoint, dial...)
	if err != nil {
		return nil, fmt.Errorf("otlp: %w", err)
	}
	return &grpcClient{conn: conn, logs: collogspb.NewLogsServiceClient(conn), metrics: collmetricspb.NewMetricsServiceClient(conn),
		headers: o.Headers, timeout: o.timeout(), sent: sent}, nil
}

func (o Options) timeout() time.Duration {
	if o.Timeout <= 0 {
		return 60 * time.Second
	}
	return o.Timeout
}

func (c *grpcClient) context() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	for k, v := range c.headers {
		ctx = metadata.AppendToOutgoingContext(ctx, k, v)
	}
	return ctx, cancel
}

func (c *grpcClient) failure(err error) error {
	if status.Code(err) == codes.ResourceExhausted {
		return &Throttled{Detail: c.conn.Target() + ": " + err.Error()}
	}
	return fmt.Errorf("otlp: %s: %w", c.conn.Target(), err)
}

func (c *grpcClient) Export(req *collogspb.ExportLogsServiceRequest) (int64, error) {
	ctx, cancel := c.context()
	defer cancel()
	resp, err := c.logs.Export(ctx, req)
	if err != nil {
		return 0, c.failure(err)
	}
	return resp.GetPartialSuccess().GetRejectedLogRecords(), nil
}

func (c *grpcClient) ExportMetrics(req *collmetricspb.ExportMetricsServiceRequest) (int64, error) {
	ctx, cancel := c.context()
	defer cancel()
	resp, err := c.metrics.Export(ctx, req)
	if err != nil {
		return 0, c.failure(err)
	}
	return resp.GetPartialSuccess().GetRejectedDataPoints(), nil
}

func (c *grpcClient) Sent() int64 { return c.sent.n.Load() }

func (c *grpcClient) Close() error { return c.conn.Close() }

// httpClient posts each request to the receiver's /v1/logs or /v1/metrics.
type httpClient struct {
	base    string
	headers map[string]string
	gzip    bool
	http    *http.Client
	sent    atomic.Int64
}

// countedBody is a request's body that counts what the transport reads from
// it. The transport reads a body only to send it, so a request that found no
// connection counts nothing, and one sent a second time counts twice.
type countedBody struct {
	r *bytes.Reader
	n *atomic.Int64
}

func (b countedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n.Add(int64(n))
	return n, err
}

func (countedBody) Close() error { return nil }

func newHTTP(o Options) (Client, error) {
	if !strings.HasPrefix(o.Endpoint, "http://") && !strings.HasPrefix(o.Endpoint, "https://") {
		return nil, fmt.Errorf("otlp: an http endpoint is a URL such as http://127.0.0.1:12800: %s", o.Endpoint)
	}
	// A redirect is not followed. A receiver that moved is configured again.
	// A redirect to a login page, followed, answers 200 with a page, and that
	// must never read as records taken.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &httpClient{
		base:    strings.TrimRight(o.Endpoint, "/"),
		headers: o.Headers,
		gzip:    o.Compression == CompressionGzip,
		http:    &http.Client{Transport: ownTransport(), Timeout: o.timeout(), CheckRedirect: noRedirect},
	}, nil
}

// ownTransport is a transport for one client, set as the default one is. On
// the shared default transport, closing the client closed the idle
// connections of every other HTTP client of the process, and anything that
// closes the default transport's idle connections, as an httptest server does
// when it closes, closed this client's: a request that had just taken one
// failed with "CloseIdleConnections called". Measured in CI, with scenarios
// pushing in parallel.
func ownTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t.Clone()
	}
	return &http.Transport{Proxy: http.ProxyFromEnvironment}
}

func (c *httpClient) Export(req *collogspb.ExportLogsServiceRequest) (int64, error) {
	answer, err := c.post(c.base+"/v1/logs", req)
	if err != nil {
		return 0, err
	}
	var out collogspb.ExportLogsServiceResponse
	if len(answer) > 0 {
		if err := proto.Unmarshal(answer, &out); err != nil {
			return 0, fmt.Errorf("otlp: %s answered with a body that is not an OTLP response: %w", c.base, err)
		}
	}
	return out.GetPartialSuccess().GetRejectedLogRecords(), nil
}

func (c *httpClient) ExportMetrics(req *collmetricspb.ExportMetricsServiceRequest) (int64, error) {
	answer, err := c.post(c.base+"/v1/metrics", req)
	if err != nil {
		return 0, err
	}
	var out collmetricspb.ExportMetricsServiceResponse
	if len(answer) > 0 {
		if err := proto.Unmarshal(answer, &out); err != nil {
			return 0, fmt.Errorf("otlp: %s answered with a body that is not an OTLP response: %w", c.base, err)
		}
	}
	return out.GetPartialSuccess().GetRejectedDataPoints(), nil
}

// maxAnswer is the most of an answer's body the client reads.
const maxAnswer = 1 << 20

// post sends one request as protobuf and returns the answer's body.
//
// A 2xx answer with an empty body is a full success, whatever its type,
// since that is how a proxy in front of a receiver often answers. A 2xx
// answer with a body is an OTLP response only when its type is protobuf, and
// only when the whole body arrived. Anything else is an error, and nothing is
// recorded as sent. Taking such an
// answer as success was measured against a real listener: an HTML page
// answered with 200, and a redirect to a login page, both left the files
// marked sent while the receiver stored nothing.
func (c *httpClient) post(url string, req proto.Message) ([]byte, error) {
	body, err := proto.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("otlp: %w", err)
	}
	if c.gzip {
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		if _, err := zw.Write(body); err != nil {
			return nil, fmt.Errorf("otlp: %w", err)
		}
		if err := zw.Close(); err != nil {
			return nil, fmt.Errorf("otlp: %w", err)
		}
		body = packed.Bytes()
	}
	hr, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, err
	}
	// net/http sets these three itself only for a body of a type it knows.
	// Without the length the request would go out chunked, and without
	// GetBody it could not be sent again on a new connection.
	hr.ContentLength = int64(len(body))
	hr.GetBody = func() (io.ReadCloser, error) { return countedBody{bytes.NewReader(body), &c.sent}, nil }
	hr.Body, _ = hr.GetBody()
	hr.Header.Set("Content-Type", "application/x-protobuf")
	if c.gzip {
		// The header OTLP asks for, so a receiver knows to unpack the body.
		hr.Header.Set("Content-Encoding", "gzip")
	}
	hr.Header.Set("User-Agent", "asz")
	for k, v := range c.headers {
		hr.Header.Set(k, v)
	}
	resp, err := c.http.Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// One byte past the most an answer may be is read, so an answer that
	// goes on past it is told from one that ends there.
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if resp.StatusCode == http.StatusTooManyRequests {
		t := &Throttled{Detail: url + " answered " + resp.Status}
		if secs, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && secs > 0 {
			t.After = time.Duration(secs) * time.Second
		}
		return nil, t
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		snippet := answer
		if len(snippet) > 400 {
			snippet = snippet[:400]
		}
		return nil, fmt.Errorf("otlp: %s answered %s: %s", url, resp.Status, strings.TrimSpace(string(snippet)))
	}
	// A success cut off before its body arrived says nothing about what the
	// receiver took. Read as an empty answer, it marked every file of the
	// request sent, and none was sent again.
	if readErr != nil {
		return nil, fmt.Errorf("otlp: %s answered %s, and its body did not arrive whole: %w; nothing is recorded as sent", url, resp.Status, readErr)
	}
	// What comes after the first MiB is never read, so an answer that long
	// is not known to have arrived whole. No OTLP response comes near it.
	if len(answer) > maxAnswer {
		return nil, fmt.Errorf("otlp: %s answered %s with more than %d bytes, longer than any OTLP response; nothing is recorded as sent", url, resp.Status, maxAnswer)
	}
	if len(answer) == 0 {
		return nil, nil
	}
	// OTLP names application/x-protobuf. A review of the OAP found that its
	// HTTP handlers answer with application/protobuf, so both are taken, and
	// any parameters are ignored.
	contentType := resp.Header.Get("Content-Type")
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/x-protobuf" || media == "application/protobuf" {
		return answer, nil
	}
	if media == "" {
		media = strings.TrimSpace(contentType)
	}
	if media == "" {
		media = "no content type"
	}
	return nil, fmt.Errorf("otlp: %s answered %s with %s, not an OTLP response; nothing is recorded as sent", url, resp.Status, media)
}

func (c *httpClient) Sent() int64 { return c.sent.Load() }

func (c *httpClient) Close() error {
	c.http.CloseIdleConnections()
	return nil
}
