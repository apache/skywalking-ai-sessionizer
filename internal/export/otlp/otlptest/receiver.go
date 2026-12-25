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

// Package otlptest is an in-process OTLP logs receiver for tests. It serves
// both transports at once, keeps every request it accepted, and can be told
// to refuse them, or to take them and reject some of their records. The scenario checks and the exporter's own tests use it,
// so the same receiver reads what a pusher sent over either transport.
package otlptest

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/apache/skywalking-ai-sessionizer/internal/export/otlp"
)

// Receiver listens on both transports and keeps what it accepted.
type Receiver struct {
	mu      sync.Mutex
	reqs    []*collogspb.ExportLogsServiceRequest
	metrics []*collmetricspb.ExportMetricsServiceRequest
	// encodings is how each request that arrived was compressed, in order,
	// accepted or not: "gzip", or empty for none.
	encodings []string
	// received is how many bytes of requests arrived, before they were
	// unpacked.
	received int64
	fail     bool
	// throttle makes the receiver ask the sender to slow down, naming
	// retryAfter over HTTP when it is set.
	throttle   bool
	retryAfter time.Duration
	// reject is how many records or data points every accepted request is
	// answered as rejected, in a partial success.
	reject int64

	web  *httptest.Server
	rpc  *grpc.Server
	addr string
}

// Start opens a receiver on two loopback ports, one per transport.
func Start() (*Receiver, error) {
	r := &Receiver{}
	r.web = httptest.NewServer(http.HandlerFunc(r.serveHTTP))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		r.web.Close()
		return nil, err
	}
	r.rpc = grpc.NewServer(grpc.MaxRecvMsgSize(64<<20), grpc.StatsHandler(encodingSeen{r}))
	collogspb.RegisterLogsServiceServer(r.rpc, &logsServer{r: r})
	collmetricspb.RegisterMetricsServiceServer(r.rpc, &metricsServer{r: r})
	go func() { _ = r.rpc.Serve(lis) }()
	r.addr = lis.Addr().String()
	return r, nil
}

// Options is how a pusher reaches the receiver over the transport named.
func (r *Receiver) Options(protocol string) otlp.Options {
	if protocol == otlp.ProtocolHTTP {
		return otlp.Options{Protocol: protocol, Endpoint: r.web.URL}
	}
	return otlp.Options{Protocol: otlp.ProtocolGRPC, Endpoint: r.addr}
}

// Client opens a client for the transport named.
func (r *Receiver) Client(protocol string) (otlp.Client, error) {
	return otlp.NewClient(r.Options(protocol))
}

// Requests is every request accepted so far, in order.
func (r *Receiver) Requests() []*collogspb.ExportLogsServiceRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*collogspb.ExportLogsServiceRequest(nil), r.reqs...)
}

// MetricsRequests is every metrics request accepted so far, in order.
func (r *Receiver) MetricsRequests() []*collmetricspb.ExportMetricsServiceRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*collmetricspb.ExportMetricsServiceRequest(nil), r.metrics...)
}

// Encodings is how each request that arrived was compressed, in order:
// "gzip", or empty for a request sent as it was.
func (r *Receiver) Encodings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.encodings...)
}

// Received is how many bytes of requests arrived, accepted or not, counted
// as they travelled: a compressed request counts its compressed size.
func (r *Receiver) Received() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.received
}

func (r *Receiver) sawBytes(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received += int64(n)
}

func (r *Receiver) sawEncoding(encoding string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.encodings = append(r.encodings, encoding)
}

// encodingSeen reads the encoding a gRPC call names and the size its message
// arrived in. The server unpacks the message before a handler runs, so a
// handler cannot tell.
type encodingSeen struct{ r *Receiver }

func (encodingSeen) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context { return ctx }
func (encodingSeen) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}
func (encodingSeen) HandleConn(context.Context, stats.ConnStats) {}
func (s encodingSeen) HandleRPC(_ context.Context, st stats.RPCStats) {
	switch in := st.(type) {
	case *stats.InHeader:
		s.r.sawEncoding(in.Compression)
	case *stats.InPayload:
		s.r.sawBytes(in.CompressedLength)
	}
}

// Reset forgets every request accepted so far.
func (r *Receiver) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs, r.metrics, r.encodings, r.received = nil, nil, nil, 0
}

// Fail makes the receiver refuse every request, or accept them again.
func (r *Receiver) Fail(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

// Throttle makes the receiver answer every request with 429 over HTTP,
// with a Retry-After of after when after is set, and ResourceExhausted
// over gRPC; or accept again.
func (r *Receiver) Throttle(on bool, after time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.throttle, r.retryAfter = on, after
}

// Reject makes the receiver answer every request it accepts, over both
// transports, with a partial success that rejects n records or data points.
// Zero answers a full success again. The requests are kept either way, as a
// receiver that took them keeps them.
func (r *Receiver) Reject(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reject = n
}

// errThrottled is the receiver asking to slow down.
var errThrottled = errors.New("slow down")

// Close stops both listeners.
func (r *Receiver) Close() {
	r.web.Close()
	r.rpc.Stop()
}

// accept keeps a request, or refuses it, and returns how many of its records
// the answer rejects.
func (r *Receiver) accept(req *collogspb.ExportLogsServiceRequest) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refusal(); err != nil {
		return 0, err
	}
	r.reqs = append(r.reqs, req)
	return r.reject, nil
}

func (r *Receiver) acceptMetrics(req *collmetricspb.ExportMetricsServiceRequest) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refusal(); err != nil {
		return 0, err
	}
	r.metrics = append(r.metrics, req)
	return r.reject, nil
}

// logsAnswer is the answer to an accepted logs request: a full success, or a
// partial one that rejects n records.
func logsAnswer(n int64) *collogspb.ExportLogsServiceResponse {
	if n <= 0 {
		return &collogspb.ExportLogsServiceResponse{}
	}
	return &collogspb.ExportLogsServiceResponse{PartialSuccess: &collogspb.ExportLogsPartialSuccess{
		RejectedLogRecords: n, ErrorMessage: "rejected by the test receiver"}}
}

// metricsAnswer is the answer to an accepted metrics request: a full
// success, or a partial one that rejects n data points.
func metricsAnswer(n int64) *collmetricspb.ExportMetricsServiceResponse {
	if n <= 0 {
		return &collmetricspb.ExportMetricsServiceResponse{}
	}
	return &collmetricspb.ExportMetricsServiceResponse{PartialSuccess: &collmetricspb.ExportMetricsPartialSuccess{
		RejectedDataPoints: n, ErrorMessage: "rejected by the test receiver"}}
}

func (r *Receiver) refusal() error {
	if r.fail {
		return errors.New("down")
	}
	if r.throttle {
		return errThrottled
	}
	return nil
}

// serveHTTP is what an OTLP/HTTP receiver expects: a protobuf body posted
// to /v1/logs or /v1/metrics, answered with a protobuf response.
func (r *Receiver) serveHTTP(w http.ResponseWriter, req *http.Request) {
	if (req.URL.Path != "/v1/logs" && req.URL.Path != "/v1/metrics") || req.Header.Get("Content-Type") != "application/x-protobuf" {
		http.Error(w, "wrong path or content type", http.StatusBadRequest)
		return
	}
	arrived, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.sawBytes(len(arrived))
	// A receiver unpacks a body that says it is compressed, as OTLP asks.
	from := io.Reader(bytes.NewReader(arrived))
	encoding := req.Header.Get("Content-Encoding")
	switch encoding {
	case "":
	case "gzip":
		zr, err := gzip.NewReader(from)
		if err != nil {
			http.Error(w, "not gzip: "+err.Error(), http.StatusBadRequest)
			return
		}
		from = zr
	default:
		http.Error(w, "unknown content encoding "+encoding, http.StatusUnsupportedMediaType)
		return
	}
	r.sawEncoding(encoding)
	body, err := io.ReadAll(from)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.URL.Path == "/v1/metrics" {
		var msg collmetricspb.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &msg); err != nil {
			http.Error(w, "not an ExportMetricsServiceRequest: "+err.Error(), http.StatusBadRequest)
			return
		}
		rejected, err := r.acceptMetrics(&msg)
		if err != nil {
			r.refuse(w, err)
			return
		}
		out, _ := proto.Marshal(metricsAnswer(rejected))
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(out)
		return
	}
	var msg collogspb.ExportLogsServiceRequest
	if err := proto.Unmarshal(body, &msg); err != nil {
		http.Error(w, "not an ExportLogsServiceRequest: "+err.Error(), http.StatusBadRequest)
		return
	}
	rejected, err := r.accept(&msg)
	if err != nil {
		r.refuse(w, err)
		return
	}
	out, _ := proto.Marshal(logsAnswer(rejected))
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(out)
}

// refuse answers a refusal the way a receiver does: 429 with the wait it
// names for a throttle, 503 for anything else.
func (r *Receiver) refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errThrottled) {
		r.mu.Lock()
		after := r.retryAfter
		r.mu.Unlock()
		if after > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(after/time.Second)))
		}
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	http.Error(w, err.Error(), http.StatusServiceUnavailable)
}

type metricsServer struct {
	collmetricspb.UnimplementedMetricsServiceServer
	r *Receiver
}

func (s *metricsServer) Export(_ context.Context, req *collmetricspb.ExportMetricsServiceRequest) (*collmetricspb.ExportMetricsServiceResponse, error) {
	rejected, err := s.r.acceptMetrics(req)
	if err != nil {
		if errors.Is(err, errThrottled) {
			return nil, status.Error(codes.ResourceExhausted, err.Error())
		}
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return metricsAnswer(rejected), nil
}

type logsServer struct {
	collogspb.UnimplementedLogsServiceServer
	r *Receiver
}

func (s *logsServer) Export(_ context.Context, req *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	rejected, err := s.r.accept(req)
	if err != nil {
		if errors.Is(err, errThrottled) {
			return nil, status.Error(codes.ResourceExhausted, err.Error())
		}
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return logsAnswer(rejected), nil
}

// Attrs flattens attributes for a check. An integer is written as int:N so
// a check can tell the two kinds the exporter sends apart.
func Attrs(kvs []*commonpb.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		switch v := kv.GetValue().GetValue().(type) {
		case *commonpb.AnyValue_IntValue:
			m[kv.GetKey()] = fmt.Sprintf("int:%d", v.IntValue)
		default:
			m[kv.GetKey()] = kv.GetValue().GetStringValue()
		}
	}
	return m
}

// Records is every log record of every request, in order.
func Records(reqs []*collogspb.ExportLogsServiceRequest) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, req := range reqs {
		for _, rl := range req.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				out = append(out, sl.GetLogRecords()...)
			}
		}
	}
	return out
}
