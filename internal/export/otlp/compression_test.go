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

package otlp_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/apache/skywalking-ai-sessionizer/internal/export/otlp"
	"github.com/apache/skywalking-ai-sessionizer/internal/export/otlp/otlptest"
)

// fileRequest is a request with one record whose body is text that repeats,
// as a landed file's does.
func fileRequest() *collogspb.ExportLogsServiceRequest {
	body := strings.Repeat(`{"ord":1,"from":"agent","parts":[{"k":"text","text":"a line of a landed file"}]}`+"\n", 400)
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{
		LogRecords: []*logspb.LogRecord{{Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}}}},
	}}}}}
}

// A receiver gets the same request whether or not it travelled compressed,
// over both transports, and is told which.
func TestACompressedRequestArrivesAsItWasSent(t *testing.T) {
	for _, protocol := range []string{otlp.ProtocolGRPC, otlp.ProtocolHTTP} {
		for compression, encoding := range map[string]string{"": "", otlp.CompressionNone: "", otlp.CompressionGzip: "gzip"} {
			recv, err := otlptest.Start()
			if err != nil {
				t.Fatal(err)
			}
			o := recv.Options(protocol)
			o.Compression = compression
			c, err := otlp.NewClient(o)
			if err != nil {
				t.Fatal(err)
			}
			want := fileRequest()
			if n, err := c.Export(want); err != nil || n != 0 {
				t.Fatalf("%s %q: rejected %d, err %v", protocol, compression, n, err)
			}
			if n, err := c.ExportMetrics(&collmetricspb.ExportMetricsServiceRequest{}); err != nil || n != 0 {
				t.Fatalf("%s %q metrics: rejected %d, err %v", protocol, compression, n, err)
			}
			got := recv.Requests()
			if len(got) != 1 || !proto.Equal(got[0], want) {
				t.Errorf("%s %q: the receiver did not get the request as it was sent", protocol, compression)
			}
			if enc := recv.Encodings(); !reflect.DeepEqual(enc, []string{encoding, encoding}) {
				t.Errorf("%s %q: the requests arrived as %q, want %q twice", protocol, compression, enc, encoding)
			}
			_ = c.Close()
			recv.Close()
		}
	}
}

// Over HTTP the body on the wire is the compressed one, smaller than the
// request, and it unpacks to the request.
func TestACompressedBodyIsSmallerOnTheWire(t *testing.T) {
	var wire []byte
	var encoding string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		wire, _ = io.ReadAll(r.Body)
		encoding = r.Header.Get("Content-Encoding")
	}))
	defer srv.Close()
	c, err := otlp.NewClient(otlp.Options{Protocol: otlp.ProtocolHTTP, Endpoint: srv.URL, Compression: otlp.CompressionGzip})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	req := fileRequest()
	if _, err := c.Export(req); err != nil {
		t.Fatal(err)
	}
	plain, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if encoding != "gzip" || len(wire) == 0 || len(wire) >= len(plain)/2 {
		t.Fatalf("the body travelled as %q, %d bytes for a request of %d", encoding, len(wire), len(plain))
	}
	zr, err := gzip.NewReader(bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(unpacked, plain) {
		t.Fatalf("the body does not unpack to the request: %v", err)
	}
}

// A pass reports the bytes that went out, not the size of its requests before
// they were compressed: the receiver counts the same number, over both
// transports. A request that reached no receiver counts nothing.
func TestAPassReportsTheBytesThatWentOut(t *testing.T) {
	for _, protocol := range []string{otlp.ProtocolGRPC, otlp.ProtocolHTTP} {
		wire := map[string]int64{}
		for _, compression := range []string{otlp.CompressionNone, otlp.CompressionGzip} {
			z, _ := zoneWithOneSession(t)
			rcv := startReceiver(t)
			o := rcv.Options(protocol)
			o.Compression = compression
			c, err := otlp.NewClient(o)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			p := &otlp.Pusher{Zone: z, Client: c, Version: "test", ServiceName: "Claude Code"}
			st, err := p.Pass()
			if err != nil || len(st.Errors) != 0 || st.Requests == 0 {
				t.Fatalf("%s %s: requests=%d, err %v %v", protocol, compression, st.Requests, err, st.Errors)
			}
			if st.Wire == 0 || st.Wire != rcv.Received() {
				t.Errorf("%s %s: the pass reports %d bytes, the receiver got %d", protocol, compression, st.Wire, rcv.Received())
			}
			wire[compression] = st.Wire
			// The next pass has nothing to send, and does not report the
			// bytes of this one.
			if st, err = p.Pass(); err != nil || st.Wire != 0 {
				t.Errorf("%s %s: a pass with nothing to send reports %d bytes, err %v", protocol, compression, st.Wire, err)
			}
		}
		if wire[otlp.CompressionGzip] >= wire[otlp.CompressionNone] {
			t.Errorf("%s: %d bytes with gzip, %d without", protocol, wire[otlp.CompressionGzip], wire[otlp.CompressionNone])
		}

		gone, err := otlptest.Start()
		if err != nil {
			t.Fatal(err)
		}
		c, err := gone.Client(protocol)
		if err != nil {
			t.Fatal(err)
		}
		gone.Close()
		if _, err := c.Export(fileRequest()); err == nil || c.Sent() != 0 {
			t.Errorf("%s: a request to a closed receiver counts %d bytes, err %v", protocol, c.Sent(), err)
		}
		_ = c.Close()
	}
}

// A compression the client does not know is refused when the client is
// made. Sent as it was, the person would believe the requests compressed.
func TestAnUnknownCompressionIsRefused(t *testing.T) {
	for _, protocol := range []string{otlp.ProtocolGRPC, otlp.ProtocolHTTP} {
		endpoint := "127.0.0.1:11800"
		if protocol == otlp.ProtocolHTTP {
			endpoint = "http://127.0.0.1:12800"
		}
		if _, err := otlp.NewClient(otlp.Options{Protocol: protocol, Endpoint: endpoint, Compression: "zstd"}); err == nil ||
			!strings.Contains(err.Error(), "zstd") {
			t.Errorf("%s: an unknown compression was taken: %v", protocol, err)
		}
	}
}
