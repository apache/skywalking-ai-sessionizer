# Export over OpenTelemetry

asz can send what it collects to an OpenTelemetry receiver, such as the SkyWalking OAP or an
OpenTelemetry Collector: every collected file and every conversation round as a log record, and
the metrics derived from them. [OTLP Records](../formats/otlp.md) describes what a receiver gets.

## Send

Name the receiver in `asz.yaml`:

```yaml
export:
  otlp:
    protocol: grpc
    endpoint: 127.0.0.1:11800   # the SkyWalking OAP's gRPC port
```

For HTTP, set `protocol: http` and `endpoint: http://127.0.0.1:12800`. Put a token in `headers`
if the receiver needs one. [Configuration](configuration.md#export) lists every setting.

To send fewer bytes, set `compression: gzip`. A collected file is text, and in one measured
sample, 324 collected files of 284 MB, gzip left 31% of the bytes. The receiver has to accept
compressed requests. OTLP requires that, but some receivers do not, and a push to one fails.

`asz collect` and `asz server` then send what is new after every collection. `asz push` sends
everything not sent yet, and exits. Each file is sent once.

## Judge runs

Closed [judge runs](judge.md) are sent only when asked, with the logs:

```yaml
export:
  otlp:
    judgments: true
```

A run is sent once it closes. Runs that closed while `judgments` was off are sent once it is on.

## Metrics

asz derives these metrics from what it collects, and sends them with the files:

- `agent.token.usage`: the tokens of each Claude Code model call.
- `agent.mcp.calls` and `agent.mcp.duration`: each call to an MCP server and the time it took.
  They need the [Claude Code plugin](claude-code-plugin.md).

They are on by default, and derived only when they will be sent: with an endpoint set and
`export.otlp.metrics` on. `asz push` derives them too, before it sends. The first derivation over a
root reaches back three days. To change that, or to turn the metrics off:

```yaml
metrics:
  enabled: true
  lookback: 72h   # 0 or none sends all the history
```

Cost, active time, sessions, lines of code, commits, pull requests and edit decisions come only
from Claude Code's own OpenTelemetry exporter, and asz does not receive it. For the SkyWalking OAP,
point the exporter at the OAP directly, as
[Metrics of the agent runtime](https://skywalking.apache.org/docs/main/next/en/setup/backend/ai-agent-conversation/#metrics-of-the-agent-runtime)
shows.

## Limit the rate

The first send carries the whole history. To spread it out, set a limit:

```yaml
export:
  otlp:
    max_bytes_per_minute: 10485760   # 10 MiB
```

The limit counts requests before they are compressed. With `compression: gzip`, asz sends less than
the limit.

## Receiver limits

A request carries up to 8 MiB, `batch_bytes`, and a single larger file goes in a request of its
own. The SkyWalking OAP accepts that. An OpenTelemetry Collector accepts only 4 MiB over gRPC unless
its receiver sets `max_recv_msg_size_mib`, as below. `compression: gzip` does not help with such a
limit, because a receiver applies it to the size after decompression too.

## See what a receiver gets

Run an OpenTelemetry Collector that writes what it receives to a file:

```yaml
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
        max_recv_msg_size_mib: 32
      http:
        endpoint: 0.0.0.0:4318
exporters:
  file:
    path: /out/logs.json
service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [file]
    metrics:
      receivers: [otlp]
      exporters: [file]
```

Point `endpoint` at `127.0.0.1:4317`, run `asz push`, and read `logs.json`. It has one line for each
request, the logs and the metrics together. Keep the `metrics` pipeline even when only the logs
matter: asz sends [metrics](#metrics) by default, and a Collector without that pipeline refuses
them, with `Unimplemented` over gRPC and `404 Not Found` over HTTP, so `asz push` fails.
