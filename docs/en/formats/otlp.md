# OTLP Records

What [Export over OpenTelemetry](../setup/export-otlp.md) sends, for anyone building or checking a
receiver: how files become log records, how they travel, the attributes every record carries, and
how the metrics are derived.

## One log record per file

A file is sent whole: one log record whose body is the file's bytes, unchanged. A receiver
stores it as it was landed, checks its digest at once, and has nothing to put back together.
Every `{seq, row, block}` reference in a round still means what it meant, because a row is a
line of the body it names. A [skeleton](session-data.md#skeletons), which takes a landed file's
place when retention removes it, is never sent: the receiver has the file it replaced, or the file
was removed before it was sent.

This is the second design. The first sent one record per line, and it was measured on one
conversation of 306 files: 39,683 records, attributes 16% on top of the body even after
trimming, and a receiver that had to track which lines had arrived before it could verify
anything. A landed file is cut at a budget and a round is cut at the same budget, so a whole file
is a small record, and the same conversation is 306 records.

Landed files and rounds are both write-once, so each is sent once. `push.state` in the storage
root lists what was sent, with the digest each file had; a file is recorded only after the request
carrying it succeeded, so a failed request leaves it for the next pass. A failed request is
reported once, as its own error, and the files after it are still tried in the same pass, unless
the receiver asked the sender to slow down, as [Rate](#rate) describes. A file that
cannot be encoded as a log record never goes in a request: a protocol buffer string must be valid
UTF-8, and one file that is not would fail every request it was in, on every pass, with the files
beside it. It is reported on its own, under its name, on every pass. asz never lands such a file
(see [Reading a record](session-data.md#reading-a-record)), but a writer outside asz can.

`push.state` also names the receivers the files went to, with one `endpoint` line each:
`grpc://host:port`, `grpcs://host:port` with `tls: true`, or the HTTP base URL. A `rejected` line
names each file of a request a receiver took while it rejected some of its records, as
[Transport](#transport) describes. An `owner` line names the owner each session is sent under, as
[One owner per session](#one-owner-per-session) describes. Every save writes every kind, so no
line is lost at the next request. An older asz passes over the newer kinds, and drops them when it
saves the file.

```text
schema 1
updated_at 2026-09-11T10:00:00Z
endpoint grpc://127.0.0.1:11800
owner <session-id> grpc:%2F%2F127.0.0.1:11800|Claude%20Code|me@laptop
pushed <session-id>/streams/main/transcript-20260911T095959.000000000Z-000001.sd 9f2c…
rejected <session-id>/streams/main/transcript-20260911T095959.000000000Z-000001.sd
```

### One owner per session

A receiver holds a session whole, so a session goes to one owner: the endpoint, the configured
service name and the `service.instance.id` it was first sent under, each percent-encoded and joined
by `|`. The service name is the one `export.otlp.service_name` sets, and it is empty when asz names
each session's service after its runtime. It is never the name a session resolves to. That name
depends on reading the session's files, and a person could not set it back.

The owner is recorded in `push.state`, and the file is saved, before the first request that carries
anything of the session goes out: a landed file, a round whose header names the session, or a
metrics request derived from it. A request whose answer never came, after a crash or a lost
connection, still leaves the session with its owner. When that save fails, nothing of the session
is sent. A session with an owner was sent, or tried to be, answered or not.

A pass that would send a session under another owner, after the endpoint, the service name or the
instance changed, holds the session. None of its files, rounds or metrics are sent, and none is
recorded as sent. Every pass says which session waits and for which owner, and `asz push` then
exits non-zero. Setting the three back sends what waited.

A removed [scenario session](../guides/scenario.md#removal-a-session-goes-once-it-is-sent) loses
its owner line once nothing of it is left: not its directory, not its conversation's directory, and
no line for any of its files.

Removing a [scenario session](../guides/scenario.md#removal-a-session-goes-once-it-is-sent)
depends on these lines. A session goes only when `push.state` names exactly one receiver, the one
the pipeline sends to, and no file of the session has a `rejected` line. A `push.state` that lists
files and names no receiver was written before these lines existed, or saved by an older asz. It
then names the receiver `unknown`, and no scenario session on that root is removed after that.

## Transport

The request is the `ExportLogsServiceRequest` of the OpenTelemetry protocol, built from the
protocol's own Go definitions and sent by the gRPC client of the official module, or posted
over HTTP with a protobuf body. Nothing about the encoding is the project's own, so any OTLP
logs receiver reads it.

| `protocol` | Endpoint | How a request travels |
| --- | --- | --- |
| `grpc`, the default | `host:port`, such as `127.0.0.1:11800` for the OAP | One connection is opened for the run and every request of a pass is one `Export` call on it. OTLP defines `Export` as a single call and answer, not a stream, so a pass is a sequence of calls on one HTTP/2 connection. `tls: true` makes the connection a TLS one, verified against the system's roots |
| `http` | The receiver's base URL, such as `http://127.0.0.1:12800` for the OAP; `/v1/logs` is appended | Each request is one POST with `Content-Type: application/x-protobuf`. The scheme decides whether the connection is TLS |

`compression` is `none`, the default, or `gzip`. With `gzip`, a gRPC call names the encoding and
carries its message compressed, and an HTTP request carries a compressed body with
`Content-Encoding: gzip`, both as OTLP defines them. The request inside is the same, so a receiver
that unpacks it stores the same files and checks the same digests. A file is sent as text: in one
measured sample, 324 landed files of 284 MB, gzip left 31% of the bytes. Both limits count bytes
before they are compressed: `batch_bytes` the bytes of the files, so a request holds the same files
either way, and `max_bytes_per_minute` the whole encoded request. OTLP requires every receiver to
support gzip, but some still do not. A Go gRPC server that does not import
`google.golang.org/grpc/encoding/gzip` answers `Unimplemented`, and the push fails with nothing
recorded as sent. The OAP takes compressed requests on both transports. This was measured on the
OAP's own server classes at commit `872b2871`, with a Java client, and not on a whole running OAP
with asz. Its HTTP server, with its OTLP logs handler, answered 200 to a gzip request and read the
request that was sent, 248,020 bytes carried as 842. Its gRPC server took the same request in a call
whose encoding was gzip.

`headers` travel with every request on both transports, as gRPC metadata or as HTTP headers,
which is where an authorization token goes. A receiver that answers with a partial success,
saying it rejected some records, has taken the request, and the protocol says not to send it
again: the count is reported on the pass line as `rejected`, and the files are marked sent. Each
file of that request also gets a `rejected` line in `push.state`, because the answer does not say
which records were rejected. A scenario session with such a file is never removed.

Over HTTP, a request counts as taken only when the answer has a 2xx status and a body that is empty
or protobuf: `application/x-protobuf`, as OTLP names it, or `application/protobuf`, whatever the
parameters. A 2xx answer with a body of any other type is an error, and so is one whose body does
not arrive whole, such as a connection that closes before the length the answer promised, and one
whose body is longer than 1 MiB, which is all the sender reads of an answer. Nothing
in the request is recorded as sent, so it goes again on the next pass:

```text
otlp: http://127.0.0.1:12800/v1/logs answered 200 OK with text/html, not an OTLP response; nothing is recorded as sent
```

A redirect is not followed. It is an error like any other answer outside 2xx, and a receiver that
moved is configured again. Before this rule, an HTML page answered with 200, and a redirect to a
login page, both left files recorded as sent that no receiver stored. The rule is the same for logs
and metrics. Over gRPC, a call that returns without an error always carries the receiver's answer.

## What every record carries

The resource, which names the service a record belongs to:

| Attribute | Value |
| --- | --- |
| `service.name` | `export.otlp.service_name`, or when empty the runtime that produced each session, read off its landed header's adapter: `Claude Code` for `claude-code-local`, `changes` and `claude-code-provider`, `Kiro` for `kiro-local`, `Codex` for `codex-local`, `Mock Agent` for `mock`. One service per kind of agent, and a root that holds both is pushed as both |
| `service.instance.id` | `export.otlp.instance_id`: who is pushing, in words the people reading the receiver recognise. A receiver lists it under the service as the instance, so put your mailbox, your name, or the machine there. Empty means `user@host` of the machine running `asz push`, which is stable across restarts. The session a record belongs to is on the record as `asz.session` |
| `service.layer` | `export.otlp.layer`, `AI_AGENT` by default, the layer the receiver places the service in. The OAP selects its rules by layer, and a layer name is upper case with underscores |
| `telemetry.sdk.name` | `asz`, so a receiver can tell these records apart from any other source |
| `telemetry.sdk.version` | the version of `asz` that sent them |
| `telemetry.sdk.language` | `go` |

The scope is `github.com/apache/skywalking-ai-sessionizer` with the same version. Each record then
says what its file is, so a receiver can route it, index it and verify it without decoding the
body:

| Attribute | Value |
| --- | --- |
| `asz.format` | `sd` for a landed file, `sf` for a round, `sj` for a judge run's stage file |
| `asz.format.version` | the version in the file's first line: `sd/1`, `sf/1` or `sj/1` |
| `asz.file` | the file's path relative to the storage root |
| `asz.file.kind` | for `sd`, the header's kind: `transcript`, `agent_meta`, `journal`, `workflow_manifest`, `workflow_script`, `changes`, `execution`, `provider_body`; for `sf`, `round`; for `sj`, `judgment` |
| `asz.file.digest` | the file's SHA-256, the digest of the body as received |
| `asz.lines` | how many lines the body has, the header and the closing line included |
| `asz.session` | the session the file belongs to; for `sf`, the session the round was assembled from |
| `asz.from_time`, `asz.through_time` | the earliest and the latest record time in the file, as the runtime wrote them, in UTC; for `sf`, the round header's own pair, the range of the files that round consumed. Absent when no record carries a time, as in a child's meta file |
| `asz.session.from_time`, `asz.session.through_time` | for `sf` only: the session's own range as of that round, when it began and its last activity so far. A landed file never carries it: it can travel before any round exists, and the last activity keeps moving, so the value there would be missing or stale |
| `asz.conversation.title`, `asz.conversation.talks`, `asz.conversation.steps`, `asz.conversation.streams`, `asz.conversation.segments`, `asz.conversation.unresolved` | for `sf` only: what a list of conversations shows, as of that round, copied off the round's header. A receiver lists conversations off its newest round per conversation and never folds |
| `asz.seq` | for `sd`: the landed sequence. With the session it names the file a round's `{seq, row}` reference points at, and the row is a line of the body |
| `asz.stream`, `asz.run` | for `sd`: the stream or workflow run the file belongs to. A `provider_body` file belongs to the session and carries neither |
| `asz.conversation`, `asz.round` | for `sf`: the conversation and the round number |

The record's time is chosen so a receiver can bound a read by a range it already holds. A landed
file is stamped with its last record time, and a file whose records carry no time, such as a
child's meta file, with the latest record time of the session as known at push, which is always
inside the session's range and cannot go stale. A round is stamped with the session's last
activity as of that round, so a receiver's newest row per conversation is the head. Every record
also carries the time it was observed.

Every scenario in the test suite is pushed to a receiver over both transports and checked against
the two tables above, in both formats, so a change to the wire that this page does not describe
fails the build. See [Scenarios](../guides/scenario.md).

## Judge runs

A [judge run](session-judgment.md) is sent only when `export.otlp.judgments` is on, with the logs,
and once it has closed: each stage file is one record, in run order, its body the file as written. A run that never closed is not sent, and neither is a run whose
files do not all read, or whose close file does not list one of them. The close file goes only once
every other stage of its run is recorded as sent, so a receiver never holds a close without what it
closes. The stage files go under the session they belong to, with the same owner as its other files. A stage file
carries the attributes every file carries, `asz.conversation`, and what a receiver needs to list a run
without decoding a body:

| Attribute | Value |
| --- | --- |
| `asz.judgment.run` | the run's number in its conversation |
| `asz.judgment.stage` | `ledger`, `targets`, `achievement`, `subtasks`, `efficiency` or `close` |
| `asz.judgment.status` | `complete`, `partial` or `failed`; on the close file, the run's |
| `asz.judgment.head.round`, `asz.judgment.head.digest` | the round of the chain the run measured |
| `asz.judgment.evaluator`, `asz.judgment.evaluator.kind`, `asz.judgment.evaluator.program`, `asz.judgment.evaluator.model` | who made the stage; the model only when known |
| `asz.judgment.targets`, `asz.judgment.achieved`, `asz.judgment.partly`, `asz.judgment.not_achieved`, `asz.judgment.cannot_verify` | on the close file only: the targets, and how many were judged at each level |

A stage file is stamped with the time it finished: the evaluation's own time, never the
conversation's.

## Metrics

asz derives these metrics from the landed files when `metrics.enabled` is on and they will be sent,
which is when `export.otlp.endpoint` is set and `export.otlp.metrics` is on, and `asz push` sends
them. `metrics.enabled` and `export.otlp.metrics` are on by default. A root that sends nothing
derives nothing, since each request waits in the spool until it is sent. The metrics are asz's own family,
named for any agent rather than for one runtime:

| Metric | Unit | One point | Attributes |
| --- | --- | --- | --- |
| `agent.token.usage` | `tokens` | the tokens of the model calls that finished in a minute, of one type | `session.id`, `model`, `query_source`, `type` |
| `agent.mcp.calls` | `{call}` | the calls to MCP servers observed in a minute | `session.id`, `mcp_server.name`, `mcp_server.source`, `mcp_tool.name`, `outcome`, `query_source` |
| `agent.mcp.duration` | `ms` | the time the runtime measured around those calls, summed | the same as `agent.mcp.calls` |

Each is a monotonic delta sum, and every value is a double. A request's resource says
`service.name` `claude-code`, which asz normalises on the way out, and its instrumentation scope is
asz's own. asz does not receive Claude Code's own exporter, so one root has one source for each
count.

### Token usage

`agent.token.usage` is derived from Claude Code transcripts. It counts what Claude Code's own
OpenTelemetry exporter calls `claude_code.token.usage`, and differs from it exactly where this table
says:

| | Claude Code's exporter | Derived from the transcripts |
| --- | --- | --- |
| metric | `claude_code.token.usage`, `Number of tokens used`, unit `tokens`, a monotonic delta sum | `agent.token.usage`, with the same description, unit and kind |
| `type` | `input`, `output`, `cacheRead`, `cacheCreation`, a point for each even when zero | the same four, zero included |
| `query_source` | `main`, `subagent`, `auxiliary` | `main` and `subagent`, from the stream the call was made on; the auxiliary calls, such as the Haiku call that names a session, never reach a transcript |
| `model`, `session.id` | yes | yes |
| `user.id`, `user.email`, `user.account_uuid`, `user.account_id`, `organization.id`, `terminal.type`, `effort`, `speed`, and the agent, skill, plugin and MCP attribution | yes | no; a transcript does not carry them |
| the other seven metrics: cost, active time, lines of code, commits, pull requests, sessions started, edit decisions | yes | no, and never estimated |
| resource | `service.name` `claude-code`, `service.version`, `host.arch`, `os.type`, `os.version` | `service.name` `claude-code` |
| instrumentation scope | `com.anthropic.claude_code`, versioned as the runtime | asz's own |
| a point's window | the exporter's export interval, wall clock | the minute the call's last fragment ended, see below |
| value | a double | a double |

The right-hand column is held to a capture of what the exporter of Claude Code 2.1.260 sent from
one short session, kept under `internal/metrics/testdata` with every identifying value
replaced, by a test that fails when the exporter sends a label or a metric this table does not
account for. A new capture enters that directory only through the same test, which replaces the
identifying values:
`go test ./internal/metrics -run TestCaptures -capture "$PWD/FILE.pb" -capture-name NAME`.

The collector derives the points from the landed files by the assembler's own rule: the usage of a
call is its last fragment's in line order, never a sum, and only a call that finished counts. A main
transcript repeats the final usage on every fragment. A child's carries streaming partials on all
but the last. A call has finished when one of its fragments reports a stop reason. A call that never
does is left out, because its usage block is a streaming stub, not a count. That is about 10% of all
calls in a corpus of 2,970 files and 365,825 records written by Claude Code 2.1.220 to 2.1.251. It
is 14.5% of the calls on child streams and 0.02% of those on main transcripts, as [Provider
calls](../adapters/claude-code.md#provider-calls) reports.

A call cut at a landed file boundary is read through following transcript files of its stream.
The call read ahead is the file's last call, whether the file ends with a fragment of it or with
records of no call after it. There is no one-file limit. Metadata, change and execution files do
not interrupt the reading, and neither do tool results. A tool result carries no call id, and in
the same corpus a call's own tool results sit between its fragments on 24% of multi-fragment calls.
Any other transcript record ends the reading: a fragment of another call, or a record of no call
that is not a tool result, such as a person's next prompt. That is where reading the next file
alone ends the call too, so a file never waits for a call the next file has counted. An unfinished child
call remains eligible when its final fragment arrives later. On a main transcript every fragment
repeats the final usage, so the call counts in full, in the minute of the last fragment read.

Under a watching collector, a file whose last call is not counted yet waits a short grace for the
next file of its stream when the file ends at a fragment of that call, or at tool results after
one, since the call may go on there. Then it is derived with what it has. When a continuation is
found, its last file starts the grace. A file whose last call is followed by any other record does
not wait: the call is over. A deferred session is retried even while other sessions keep changing.
An unfinished call is not marked counted when the grace expires, and a fragment of a finished call
that lands after the grace no longer moves it. A single pass, the backfill over history that
already exists, derives with what is there and never waits. A call is never
counted twice, however many files its records reach, and a record the runtime re-emitted before a
context reset is the same call again.

### Calls to MCP servers

`agent.mcp.calls` and `agent.mcp.duration` are derived from the execution records the
[Claude Code plugin](../adapters/claude-code-plugin.md#calls-to-mcp-servers) writes, never from a
transcript, which does not say which server ran a call or how long it took. No runtime writes a
metric of its own for these, so there is no exporter to compare them with.

One record is one call. It is counted once per session by the record's own id, in the minute it was
observed. `mcp_server.name` is the server the plugin reported. `mcp_tool.name` is the runtime's
name for the call after `mcp__<server>__`, where that name splits exactly, and otherwise the whole
name. The server and the tool together name the target a call reached, which a receiver can treat
as an endpoint of the agent. `mcp_server.source` is where the server's configuration came from,
such as `user`, `project` or `dynamic`. `outcome` is `returned`, `failed` or `interrupted`.
`query_source` is `main` or `subagent`, from the stream the call ran on.

The duration is Claude Code's own time around the call. It includes any waiting before the call
started, and it is not the server's own time. Divided by the calls of the same series, it is the
mean. Measured on Claude Code 2.1.282, every record carried a duration, failures included. A call
the permission check denied runs no hook, so it is not counted. Nothing says whether a tool reads
or writes, because Claude Code passes a tool's annotations to neither the hooks nor the transcript.

### Windows and the first pass

Points are summed per minute and attribute set, and the windows of one series never overlap: a point
takes its minute unless the series already has a point at or past it, as when two children ran in
the same minute or a child's file landed later, in which case it follows the series' last point. No
point of a series is ever thrown away for another. The first derivation over a root with history is
bounded by `metrics.lookback`, 72 hours unless set, so a new deployment over a source with months of
history does not send all of it. A session the first pass did not finish keeps that look-back across
retries and restarts, whether a file waited for its grace or an error stopped the session before its
later files. Once every file of the session is derived, a later new file is derived whole. Before a
request enters the spool, an immutable receipt under the session's `metrics/` records its exact
bytes and the calls it counted. If saving progress fails, the retry uses that receipt even when more
source fragments have arrived, so its accounting still matches the request already written. The
retry applies every such receipt before it derives any file again, and a receipt only moves a series
forward. So a file that waited for its grace in the failed pass takes a window after the ones
already in the spool, and no two windows of a series overlap.

The points wait in the storage root's `_metrics/` spool, one write-once file per landed file with
points, and go out in order under the same budget and the same once-only rule as the files.
`export.otlp.logs` and `export.otlp.metrics` switch the two things a push sends, the files and
rounds as logs and the spool as metrics, so a receiver that takes one and not the other is sent what
it takes. On the way out the resource is normalised to asz's identity, the service, the layer, the
sender, so the OAP holds one service for the runtime. A receiver that answers with a partial success
has taken the request, and the protocol says not to send it again: the rejected records or points
are counted on the pass line as `rejected`, the file is marked sent, and `push.state` gets a
`rejected` line for it.

## Rate

A first push sends the whole history of the storage root, which can be hundreds of megabytes, as
fast as the receiver takes it. `export.otlp.max_bytes_per_minute` caps the encoded requests, counted
before they are compressed: a pass waits before a request until a minute's budget, refilled
continuously and never holding more than a minute's worth, covers the request's encoded size. With
`compression: gzip`, a limited push therefore sends less than the limit. The budget starts full, so
a pass that sends a few new files never waits, and a request larger than a minute's budget waits for
a full one and leaves it empty. Zero, the default, is no limit. `asz push` still sends everything
before it exits, and the pass line's `paused=` field says how long it waited.

A pass goes session by session, the session landed first going first: its files, then its
rounds. A receiver rebuilds a session once it holds both, so during a long first push the sessions
become complete one after another rather than all at the end.

A receiver that answers `429` over HTTP or `ResourceExhausted` over gRPC is asking the sender to
slow down. The pass stops there, leaves the rest for the next pass, and empties the budget, so the
next request waits a whole minute's worth when a rate is set. In watch mode a `Retry-After` longer
than the interval is honored.

## Size

A request carries at most `export.otlp.batch_bytes` of file bytes, 8 MiB by default, which keeps a
request under the 10 MiB the OAP's HTTP server accepts. A file larger than that is sent alone, in
a request of its own. A landed file is cut at
`max_delta_bytes`, 2 MiB by default, and a round is cut at `parse.max_round_bytes`, also
2 MiB, so a request normally carries several files. A source record larger than the budget lands
alone, with its largest payloads omitted until the file fits: the largest source record in the
measured corpus is a 4.6 MB pasted screenshot. There are two exceptions. A record still larger than
the budget with every payload omitted lands as it is, keeping its identifiers, its label and its
list of parts, so its file is larger than the budget, as
[Too large to land](session-data.md#too-large-to-land) says. A round covering one landed file is
published whole.

The receiver's limit must cover the largest single request. The OAP accepts 50 MB over gRPC and
10 MiB over HTTP by default. An OpenTelemetry Collector accepts 4 MiB over gRPC and 20 MiB over
HTTP unless its receiver is configured otherwise, so its gRPC receiver needs
`max_recv_msg_size_mib` raised, as the example in [Export over OpenTelemetry](../setup/export-otlp.md#see-what-a-receiver-gets) does.
Setting `compression: gzip` does not get a request under such a limit, because OTLP has a receiver
apply its limit after decompression too.
