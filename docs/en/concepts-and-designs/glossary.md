# Glossary

Every word this project uses with a fixed meaning, and what each one is **not**. It is
runtime-agnostic throughout: no agent product's vocabulary appears here. For what one runtime calls
these things, see the [Claude Code glossary](../adapters/claude-code-glossary.md).

Where a word is easy to confuse with a neighbour, the entry says so — those pairs are where most
misreadings start.

---

## The two boundaries

Everything else is defined relative to these.

**Conversation** — the durable ownership boundary, and the unit of storage, analysis and export.
Its identity is **supplied, never inferred**: an adapter reports it or an application provides it.
Grouping by person, account, timestamp proximity or session id is not permitted.
*Not:* a person, an account, a session, a trace, or a time range.

**ExecutionStream** (usually just **stream**) — the ordered continuity boundary. Model-message
continuity is evaluated inside one and never across two. A child agent always creates or continues a
distinct stream.
*Not:* timestamp order, and not a sequence of prompts.

**Stream role** — what a stream's lineage is to the session. **main** is the parent lineage. **child**
is a child agent: a program the agent started, with a loop and a context of its own. **auxiliary** is
a plain model call the agent made inside its own work, with a prompt of its own — the same agent,
not a second one. It is a stream only so the continuity check does not run across it, and the call
that opened it stays a tool step. **judge** is reserved for an evaluator scoring the agent.
*Not:* auxiliary is not a subagent, and it is not a context reset. The caller's context continues
unchanged around it.

## Structure

**Segment** — an activity window. It sits above Session and cuts **across** every stream beneath
it, so it is a time window rather than a branch of the tree. It says where the work happened, not
whether the work has finished.
*Not:* a turn, a Talk, or a new conversation.

**Session** — the source-runtime context a record came from, carried as provenance. One conversation
may contain several; a session belongs to exactly one conversation.
*Not:* an agent, a stream, or a conversation. It is **not** a grouping key.

**Context epoch** (usually **epoch**) — the lifetime of one model context within a stream. A stream
that never resets has exactly one. A reset is taken only from an explicit boundary record.
*Not:* a token-count threshold, and never inferred from a message-list mismatch.

**Talk** — one readable interaction: an input from outside the agent, the work that followed, and
the output. A Talk starts on external input, or on a run whose records state no trigger at all.
Everything a Talk delegated stays inside it.
*Not:* an exact provider request, and not one per prompt.

**Run** — one loop the agent performed in response to one trigger. A Run averages thirteen provider
calls, so it is emphatically **not** a single model call. The agent does not start its own: every
Run is triggered from outside the loop, by input or by the runtime reporting a child has finished.

**Step** — one observed occurrence inside a Run. The leaves of the tree.
*Not:* an inferred event. A step that cannot be observed is reported unavailable.

## Step kinds

| kind | is |
| --- | --- |
| `message.external` | input originating outside the agent, typically a person |
| `message.assistant` | agent output visible to the requester |
| `message.synthetic` | an assistant-role record **the client fabricated** — a connection loss, a provider error — surfaced inline so the requester sees it. Never counted as agent output. |
| `context.injection` | material the harness put into model context: instructions, memory, catalogues, reminders |
| `llm.call` | one provider attempt: its ordered input and its response |
| `thinking` | reasoning content attached to a response |
| `tool` | one tool use — the request, what ran, and what came back, as **one** step |
| `agent.call` | a request to start or continue a child agent |
| `agent.launch_ack` | acknowledgement that a child started. **Not** its result. |
| `agent.output` | the child's final output, owned by the **child** stream |
| `runtime.notification` | the runtime telling the parent a child completed |
| `epoch.boundary` | an explicit model-context reset |
| `epoch.summary` | the carried-forward summary that reset produced |
| `history.change` | where a call's history is not the one before it with more after it. **Not** a reset, and it names no cause |
| `error.api` | a provider error |
| `control.interrupt` | an externally initiated interruption |
| `control.permission` | a permission decision or mode change |
| `control.command` | a runtime command invoked in-line |
| `turn.duration` | a runtime-reported duration for a completed turn |

**A tool use is one step, not three.** The request and the result are separate records, often far
apart, but they pair one to one and a reader thinks of them as a single event. A tool whose result
never arrived carries `result: unavailable` — it is not dropped and not given an empty result.

## Relations

The tree carries **containment only**: every node has at most one parent. Everything else is a
typed relation carrying its own correlation quality. Cross-stream flow is never containment.

| relation | reads as |
| --- | --- |
| `starts` | an agent call → the child stream it created |
| `reports` | a notification → the child that finished |
| `ends_with` | a child stream → the step carrying its final output |
| `result_of` | a record → the tool use whose result it carried; and a stream's final step → the call that started it, when that call received it as its result |
| `follows` | an epoch → the epoch it continues after a reset |
| `summarizes` | a summary → the reset that produced it |
| `in_segment` | a Talk → the activity window it falls in |
| `retries` | an attempt → the attempt it replaced |
| `cancels` | an interruption → the operation it ended |
| `input_of` | a record → the provider call whose input it was part of |
| `decides` | a permission decision → the step it was made about |

Each name is a verb, so an edge reads as a sentence from its start to its end.

## What a record carries

The role names a record's identifiers play. A runtime's own field names stop at its adapter; these
are what everything above it sees.

| role | is |
| --- | --- |
| `id` | this record's own identity |
| `parent` | its containment parent |
| `call` | the provider call it is a fragment of |
| `run` | the agent loop it belongs to |
| `batch` | the group of children it was started with. A join key; nothing in the model corresponds to it. |
| `stream` | the lineage it was written in |
| `continues` | the record a new model context resumes from, across a reset |
| `tool` | the tool use this record is about, where the runtime says so outside the content |
| `child` | the child agent stream this record names |
| `time` | when the runtime says it happened |
| `trigger` | what started the run: `external`, `notification`, or `unknown` |

The class of a model call, which a record carries as a flag where its runtime says it:

| class | is |
| --- | --- |
| `turn_call` | a turn of its stream: the next call of the stream goes on from its history |
| `internal_call` | a call the framework made for its own purpose, such as a summary, which takes **no** part in the history of its stream. Not a turn, and not a child agent either. |

A LangChain call that carries neither flag has an unknown class, and its history is never compared.
Claude Code writes neither flag, since every call its transcript records is a turn call.

## Qualification

Nothing is presented as observed unless it was observed.

**Correlation quality** — on every join between two records:

`exact_unique` · `exact_ambiguous` · `strong_inference` · `weak_inference` · `unresolved` ·
`conflict`

An exact identifier does **not** guarantee a unique match. Where several candidates share a key the
relation stays `exact_ambiguous` and nothing chooses one. A `conflict` is never overwritten by a
later agreeing observation.

**Claim state** — how a claim was arrived at: `observed_replayable` · `observed_report_only` ·
`proposed` · `unavailable`.

**Content state** — for any referenced payload: `available` · `redacted` · `omitted` · `hash_only` ·
`size_only` · `truncated` · `unavailable` · `too_large` · `removed`.

## Storage

**Landed record** — a source record converted once into
[Session Data](../formats/session-data.md#record) and written to a `.sd` file. Its content becomes
parts, and its identifiers take role names. It does not always keep the source record whole. It
keeps its line number counting from 1, byte offset, size, and the first 12 hexadecimal characters
of the SHA-256 of its bytes. Where a part carries the source's own JSON, such as a call's input,
it keeps those bytes apart from whitespace between tokens (see
[What data holds](../formats/session-data.md#what-data-holds)), unless they hold a byte that is not
valid UTF-8: such JSON is taken out, keeping its size and digest. Content the dialect cannot describe
keeps every one of its bytes in an `unknown` part, so nothing is guessed or dropped. When those
bytes are not valid UTF-8, all of them are kept as base64 (see
[Parts](../formats/session-data.md#parts)). A reader is handed parts, so it never meets a
runtime's shape. The digest still ties each record to its source.
Write-once and read-only: temporary file, fsync, `chmod 0444`, rename. Never appended to.
*Not:* a copy of the source record.

**Skeleton** — what takes a landed file's place when retention removes it: a `.sk` file that keeps
every record and part in its place, with every identifier the index reads, and no content (see
[Skeletons](../formats/session-data.md#skeletons)). The index, and so the chain, are the same with
it as with the landed file. Never sent to a receiver; a pull copies it with the snapshot it is in.
*Not:* a summary of the file, and not a landed file: its text is gone from the root.

**Delta** — one file of landed records, covering a contiguous run of a source. A source becomes many
deltas over time.

**Cursor** — how far collection got in one source, committed **after** the data lands. That order
makes a crash repeat data rather than lose it.

**Sequence** — a landed file's number, monotonic across every stream in a session. It is what lets
progress be tracked with a single watermark.

**Watermark** — how far a stage has got, as a sequence. They trail each other:
`assembled ≤ indexed ≤ landed`.

**Index** — a derived lookup structure over landed records. Holds identifiers, never content.
**Disposable**: delete it and it rebuilds; a schema change discards rather than migrates. Nothing
downstream may treat it as authoritative.

**Round** — one immutable, digest-chained delta of conversation structure. Round N names round N−1's
digest. A round carries no wall-clock time, so the same evidence reproduces the same bytes.

**Chain** — a conversation's rounds in order.

**Fold** — applying every round in order. `fold(rounds 1..N)` **is** the conversation as of round N;
there is no other state. Last writer wins per entity; absence means unchanged; removal is an
explicit tombstone; order is chain order and never timestamp order.

**Revision** — the round number that produced a version of an entity. Derived from chain position,
not counted per entity, so a round can be re-derived without replaying the chain.

## Judging

**Judge run** — one measurement of a conversation at one head of its chain: the ledger, then the
targets, their achievement and the labels of their work, each stage given to an evaluator, then the
close. Made only when a person asks, as often as they ask. See
[Conversation Judge](conversation-judge.md).
*Not:* a round. A run is a judgment about the conversation, not part of it, and never changes the chain.

**Target** — an outcome the person asked for, with criteria that could be checked. Its cost is the cost
of the talks that serve it.
*Not:* a topic, a talk, or an input. One input can set two targets, and one target can take many talks.

**Goal** — the targets that serve one result the person asked for. A conversation can hold one goal or
several. A goal has no criteria and no score of its own: it groups targets for the report.
*Not:* a topic or a session. Shared words, files, a repository or neighbouring turns do not make one goal.

**Input relation** — how an input from the person relates to the inputs before it: it starts a goal,
goes on with one, adjusts one, returns to one, or is unclear. A relation to a goal names the earlier
input of that goal it follows.
*Not:* a [relation](#relations) of the conversation model, which joins two nodes from recorded evidence.

**Evaluator** — what decides a judged stage: an agent CLI asz runs, or a model API asz calls. It reads
the conversation only through the navigation, and it names and labels. It never gives a number.
*Not:* the judge stream role, which is reserved for an evaluator's own work recorded as a stream.

**Ledger** — what every model call of a conversation consumed and cost, computed by asz with no model.
Each call is counted once, under one owner.
*Not:* a bill. A call with unknown usage is counted as unknown, and one with no price is unpriced.

**Kit** — the prompts and answer schemas that drive every evaluator, named in every stage file by its
digest.

**Navigation** — the read-only tools an evaluator reads a conversation through, from an overview down
to one record, every answer bounded and pinned to the run's head.

## Pulling

**Remote** — an asz server this machine pulls conversations from, named in its configuration. Its name
names its copies here and stays the same when its address changes.
*Not:* an OpenTelemetry receiver asz pushes to, and not a source asz collects from.

**Snapshot** — one conversation's evidence as of one head, frozen: its rounds through that head, its
landed files and skeletons through the head's last sequence, and every published entry of its
session's provider store. A server freezes one for a pull, and a pull makes one here. Its evidence
never changes, nothing collects into it, and it expires. The judge runs in it expire with it.
*Not:* a round, and not a backup of a root: it holds one conversation as of one head.

**Tag** — a snapshot's name: the time it was published, to the nanosecond, such as
`20261025T103200.123456789Z`. It is never used twice in a conversation's history.
*Not:* a round number, and not a version of the data.

**Freeze** — what a server does for a pull. It lists the head's evidence, links or copies each file
into a private directory with its size and digest checked, checks the source held still, and publishes
the result as a snapshot.
*Not:* a lock on the source. Collection never waits for it.

**Manifest** — the list of a snapshot's files, each with its kind, size and SHA-256, and the head they
hold. Its digest is taken over a canonical form of that list.
*Not:* the evidence itself, and not a round.

**Lease** — a reader's hold on a snapshot. Here, a snapshot is not removed while a lease on it is
open. On a server, a lease is bound to the token that took it, and does not keep its snapshot from
expiring: only a request at work on it does.
*Not:* a lock. It keeps no other reader out.

**Archive** — the files of a snapshot that one pull asks for, as one gzip-compressed tar, fetched in
ranges and checked against its digest.
*Not:* a snapshot, and not a complete export of a conversation. It holds only the files the pulling
machine lacks.

**Token** — what a client sends with every request to a server that serves pulls. The server keeps
only its SHA-256.
*Not:* a lease. A token says who asks. A lease says which snapshot is held.

## Adapters

**Adapter** — what turns one runtime's data into landed records. Named for the runtime **and** the
collection posture, because the posture changes what can be promised about completeness.

**Transport** — how records arrive: reading local files, or receiving a push.

**Dialect** — how records are interpreted: one runtime's schema. A push receiver and a local reader
for the same runtime share a dialect and nothing else.

**Glossary** — what one dialect calls each thing named here, so a reader can see either vocabulary.
An empty entry means the runtime has no word for it, which is an answer rather than a gap.
