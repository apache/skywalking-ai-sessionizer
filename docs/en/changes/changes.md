# Changes in 0.7.0

> In development, not yet released. `tools/release/release.sh prepare 0.7.0` removes this note.

## Conversation judge

- `asz judge` measures one conversation at its current head: the targets the person set, whether each
  was achieved, what each cost in tokens, money and time, and how much of that went to avoidable work.
  It runs only when a person runs it, at a newer head or the same one as often as asked, and each run is
  kept. See [Conversation Judge](../concepts-and-designs/conversation-judge.md) and
  [Judge a Conversation](../setup/judge.md).
- A run has six stages: the ledger asz computes, then targets, achievement, sub-tasks and efficiency,
  each given to its own evaluator, then the close file that prices every decision from the ledger. An evaluator
  names and labels and never gives a number.
- Evaluators are the agent CLIs `claude`, `codex` and `kiro-cli`, run with their own tools switched
  off and the conversation as their only tools, or a model API asz calls itself: Anthropic's Messages
  API, any OpenAI chat completions endpoint, or Amazon Bedrock's Converse API. One kit of prompts and
  answer schemas drives them all, and every answer is checked against the conversation before it is
  kept.
- Evaluators read through a read-only navigation, from an overview down to one record, every answer cut
  at 16 KiB and pinned to the run's head. An agent CLI gets it as an MCP server, `asz judge mcp`.
- Each stage is one [Session Judgment](../formats/session-judgment.md) file, written once in the
  session's `judgments/` directory. A closed run is sent over OTLP, one record per stage file, when
  `export.otlp.judgments` is on; it is off by default. See [Judge runs](../formats/otlp.md#judge-runs).
- A run is admitted in one decision, under the root lock, and recorded in `run.json`: who
  started it, the head and window it judges, and `judge.hide`. A conversation has one run or regroup at
  a time. Each run holds an activity lock, `.active`, while it or a regroup of it works, and retention
  removes nothing of the session meanwhile. `asz judge -list` says whether each run is closed, running,
  stopped or unknown, and who started it.
- `judge.max_steps` refuses a run that would judge more steps before anything is made, and
  `judge.run_timeout` ends a run's work after that long; `-max-steps` and `-run-timeout` set them for
  one command. Both are off by default. Once a run's work ends, at its limit or an interrupt, no
  evaluator call starts, and the run keeps what finished and closes within two minutes.
- asz never collects its own evaluators' sessions: `kiro-local` leaves out every session with a
  workspace inside the storage root, and an agent CLI runs without `OTEL_LOG_RAW_API_BODIES`. An
  evaluator's `max_turns` bounds the tool calls of `codex` and `kiro-cli`, which have no option of their
  own, through their navigation server.
- `asz server` judges on its own when `judge.server.enabled` is on: after a pass, one conversation at a
  time that nothing was collected for in `judge.server.idle_after` and whose collection and parse were
  complete, at most `judge.server.runs_per_day` in 24 hours. A conversation is judged again each time it
  goes on and goes quiet: a run takes the main talks whose view changed since the last automatic run
  that judged them, judged in parts when larger than `judge.max_steps`. Each automatic run, one admitted
  or one refused for its size, leaves a record in `_judge/runs/`, written before an admitted run is
  reserved. See [Judge in asz server](../setup/judge.md#judge-in-asz-server).
- A window's end takes in the change and execution records of the work it selects, which a talk's span
  leaves out, so they are shown to the run.
- `asz judge -round N` judges a conversation as it was at round N of its chain.
- `asz judge -from T -to T` and `-from-id ID -to-id ID` judge a window: whole main talks, each with every
  sub-task it started. The talks before the window are context, and nothing after it is shown.
- A run ends with a final statement: each target's level, basis, criteria met, cost, avoidable cost and
  time, and two scores, achievement and efficiency, with what the judging itself consumed.
- Each target ends in a class, most severe first: contradicted, reverted, not achieved, partly,
  achieved, cannot be verified, or cancelled or replaced. It has a record's score and a final score
  that applies the contradictions and undoing of the deliveries standing at the end; what its rework
  cost, priced by how its calls were labeled; the person's corrections; and its file operations. asz records a finding where each
  problem happened.
- The targets stage groups targets into goals, the targets that serve one result the person asked for,
  since a person often works on unrelated things in one session. It says how each input relates to the
  inputs before it: it starts, goes on with, adjusts or returns to a goal, or is unclear. A goal keeps
  how what it asked for changed, and its main target when the person's words show one.
- The achievement stage records each target's deliveries in order: delivered, undone and delivered
  again, each shown by the reply or the tool step that did it. A contradiction ties evidence that a
  delivered result is wrong to the delivery it concerns, and names the conclusion or the criteria it
  disproves.
- Each criterion says why its state holds, and what the steps it cites show: an excerpt exactly as
  recorded, the step's status as the record gives it, and the evaluator's reading. When asz changes a
  state, its own reason is shown and the evaluator's kept apart.
- Each target has an account of what was done for it: for a question, what was checked, what was ruled
  out and the answer; for a change to another system, each operation with its request, its response and
  what confirmed it.
- A run lists the file operations the record shows: the files workspace change records captured, and
  the files the requests of editing tools name that no record of their step names, read by each runtime's
  adapter. A target's account groups its operations by what they were for.
- The achievement and efficiency stages record findings: a problem anchored at the step where it
  happened, why, and what would have avoided it. A finding proposes and never changes a score.
- The achievement stage records each round of rework: an earlier attempt, what showed it had to be
  done again, the person, a check or a tool, and the redo, in that order, with the cause: the agent's
  error, a changed requirement, or unknown.
- `asz judge -reference SRC` compares a run with what a person concluded: a file, an http or https
  URL, or a source a configured command fetches, such as a ticket. Each source is saved with a
  manifest before any evaluator runs. A `reference` stage finds the conclusions it holds and how far
  each can be trusted, and a `divergence` stage says how the conversation compares with each: reached,
  contradicted, not observed, unknown or not applicable, with rollbacks the source reports and why the
  work went another way. What contradicts or rolls back a standing delivery applies to the final score.
- A source can be fetched by one tool of an MCP server, remote over Streamable HTTP or local over its
  standard input and output, such as a Jira server. asz speaks the protocol's revision `2026-07-28` and
  the four revisions before it. `asz judge -reference-tools SRC` lists the server's tools. A URL is kept
  without its query, a server without its path, and a failure as a class and a detail asz builds. The
  fetch's secrets are removed from everything kept, inside JSON strings however escaped.
- `asz judge -goals FILE` regroups a run by a person's goals, a plain list in their own words, and
  `-regroup N` regroups a closed run. One evaluator call places each target in the goal it serves, and
  asz compares the two groupings goal by goal: agree, split, merged, missed, absent or unknown. The
  regroup is a versioned file beside the run, which is never changed. `-show` follows the person's
  goals. A goal is absent only when every target was placed: a target left out may serve it.
- `asz judge -show` prints the latest closed run, or the one `-run N` names, as a tree, goal by goal:
  each target's status and why, its score, its criteria, what was done and what it is missing, then
  the overall assessment and result, with no id or step address. `-format markdown` prints the
  conclusions alone, and `-format html` a page of the details that opens as a file, drawn with
  Horizon's design, with the steps its evidence rests on.
- A claim that something did not happen stays the evaluator's judgment: a verdict of not observed, a
  question never asked, an assumption never checked, and a person's goal nothing worked on. Beside it
  asz reports how much of where it would show the evaluator was given, in steps: those it opened, those
  only named in a list, those not given, and those whose evidence no one can be given. For the two
  causes the evaluator names the step where the question or the assumption arose. See
  [A claim of absence](../concepts-and-designs/conversation-judge.md#a-claim-of-absence).
- asz derives a target's level from its criteria, which carry ids. Evidence that does not hold weakens
  the decision: a criterion with no valid citation, or resting only on the agent's own words, is
  unknown, and an avoidable label with no citation is left out.
- A sub-task is the work the agent gave to a sub-agent or a helper stream, nested as deep as the agents
  went. Each is judged once: its outcome, whether its report back is true to its own work, whether it
  was used, whether giving it away was reasonable, and what its own cost was.
- Each evaluator call has a reading budget, `judge.read_bytes`, counted in bytes of the answers the
  navigation gives it. An answer that would read past it is refused whole, and the stage records what
  was read. Inputs say how many images came with them, which the view's text leaves out.
- A stage gives its evaluator the rows it answers for in the prompt, and is cut into calls when they do
  not fit: the targets stage as a scan that carries the catalogue, achievement one call per target, and
  sub-tasks and efficiency side by side. A call is given only its own targets, and the targets found so
  far take at most `judge.state_bytes` of a scan call's prompt. A call is tried once more when it gives
  nothing readable, and each stage records how it ran. `asz judge -mode` chooses.
- What judging consumes is counted per model request as the provider reported it: claude through its
  event stream, an API from each response; codex says one total per call. A running stage prints what
  it has consumed every `judge.progress`, and its totals when it ends.
- A sub-task's task can be found `misdirected`, its scope, instructions or command wrong when given, and
  the asking agent `misled` by a report found untrue. Each avoidable cost names whose doing it was: the
  main agent's, for a wrong task and what followed from it, or the sub-task's, when a right task's own
  work went wrong. The final statement says what sub-tasks caused.
- A Bedrock evaluator can use a Bedrock API key, sent as a bearer token, in place of AWS credentials.
- A talk serving several targets is cut at its inputs: each call goes to the targets the last input
  before it directed work to.
- `asz measure` prints what a conversation's model calls consumed, per talk with the child agents it
  started, at any depth, and what they cost where an optional price file prices them. It calls no model.
- A Claude Code call that never finished counts what it read, and its output is unknown. Claude Code
  writes the input side of a response when the response starts: over the local conversations, 56,919
  finished calls with several fragments had the same input side on every fragment. Inside a child
  agent's transcript the final fragment is often missing; in one conversation, 698 of 1,309 child-agent
  calls, whose cache reads alone added 36% to the conversation's.
- The asz.view document carries each model call's `model`, read from the same record as its usage.

## Session Data

- A `dropped` entry's `why` is a short code, such as `provider_verifies`, and no longer a sentence.
  A reader that shows a reason gives it in words: `asz show` does, and so does asz.view, whose
  document is unchanged. A value that is no code is shown as it is, so files landed before read as
  they did. In one measured root of 1,274 landed files, all 44,562 entries held the same sentence.
  A receiver that shows `why` from a landed file itself shows the code until it has the table. See
  [Dropped](../formats/session-data.md#dropped).

## LangChain receiver

- On Windows, a collection pass no longer fails when it reads a request that is just being put in the
  inbox. The request was kept, and a later pass collected it.

## Export

- `export.otlp.compression: gzip` compresses every request, over gRPC and over HTTP. The default is
  `none`, as before. A landed file is sent as text: in one measured sample, 324 landed files of
  284 MB, gzip left 31% of the bytes. The receiver has to accept compressed requests. See
  [OTLP Records](../formats/otlp.md).
- `wire=` on the line of `asz push` is the size of the requests that went out, after compression. A
  request that never reached a connection no longer counts. `max_bytes_per_minute` still counts
  requests before compression.

## Conversation view

- A tool call that shares a record with the agent's text reads as its arguments in asz.view, on the
  page and to the judge's evaluators, never as that text. Measured on a local root, 10 of 25 LangChain
  tool calls shared a record with text, and 3 of 109,397 Claude Code ones. A queued command still reads
  as its prompt. See [asz.view](../formats/asz-view.md).

## Codex

- `codex-local` collects the threads Codex writes on this machine, with nothing to configure in
  Codex. It is on by default, reads `CODEX_HOME` or `~/.codex`, and does nothing where Codex is not
  installed. A session is the thread a person started and every thread Codex started under it, each
  a stream, and is named by the name Codex's index gives that first thread, or until it gives one
  by the first line of what the person first typed. See [Codex](../setup/codex.md) and the
  [Codex adapter](../adapters/codex.md).
- A thread is read when Codex 0.180 or a later Codex began its file. What joins a thread to the
  thread that started it was measured on that version only, 24 thread files of 12 sessions. A
  thread an earlier Codex began is counted and not read, and `asz sources` and a pass say how many.
  The shapes of the records were measured on 754 thread files of Codex 0.145 to 0.174, 167,362
  records.
- A thread is collected while its file is plain. Codex compresses a file seven days after its last
  record, and asz does not read a compressed file: it counts it, as it counts a thread a person
  archived and the threads that one started. `asz sources` and a pass say how many.
- A thread file whose header Codex has not finished holds back the automatic judge, since it can be
  a thread of any session. When nothing has written it for 10 minutes, it is counted as one that
  cannot be read, and holds nothing back.
- What a person typed is read from the item Codex's interface showed, in a thread a person started.
  The message Codex sent the model holds the same words among text the runtime wrote, and is landed
  whole. A thread whose header says nothing of what started it, and names no thread it came from,
  is a person's.
- A call that started an agent is joined to the thread it started. A turn an error ended is an
  `error.api` step, with the error's message as its text. An encrypted thought is not landed: its
  size is named in `dropped`, with the new reason `provider_encrypted`, and its summary is the
  `thinking` step.
- A call a script made inside Codex's `exec` tool is a `tool` step: a command, a call to an MCP
  server, a file change, a search. It is read from the item the interface showed, the only record
  of it, with whether it failed. The files a nested patch changed are a `changes/1` record beside
  its result, `captured_by: codex`, so the Changes of a Codex conversation are counted and shown.
- A thread Codex starts by itself to review a step is a stream of its session, joined through the
  thread its own header names. What each review decided is a `control.permission` step of that
  stream, and the new `decides` relation joins it to the call it was about. No record names that
  call, so the join is an inference from times, `strong_inference`: the call is the one of the
  starting thread that was written before the review's turn began and had no result yet when the
  review answered. A call written while the review ran is not joined. Of 3,599 measured decisions
  3,585 are joined, and each of the other 14 is an open `decided_step` reference. The command of a
  script a decision was about is not joined.
- A command a person declined is a step of a Codex conversation, read as failed, and a
  `control.permission` step beside it. Its item is the call and the decision at once, so `decides`
  joins the two as `exact_unique`: assembly joins a decision to a call written in the same record
  before it compares any time. A command a person ran with an exclamation mark is a
  `control.command` step, and no `tool` step. Measured once each, on Codex 0.180.
- A Codex agent that finished reports to the thread that started it. The notice Codex writes there,
  a `SubAgentActivity` item of kind `completed`, and the note with what the agent sent back, an
  `agent_message`, are each a `runtime.notification` step, joined to the agent's stream by a
  `reports` relation as `exact_unique`. The note names its author by path, and the notices in the
  same file hold that path beside the thread's id, so each answer is joined to its own thread when
  several agents are at work, also when that thread's file is read passes later. The task an agent
  was given is a `context.injection` step of the agent's thread. It is encrypted, so the note holds
  its size and not its text. Measured on Codex 0.180, 6 threads a call started in 3 sessions. A
  message an agent sent while it worked is a `context.injection` step too, and reports nothing.
- What a Codex tool said to the person while the agent worked, `send_message_to_user_async` or
  `request_user_input_async`, is a `message.assistant` step. Only the item the interface showed
  holds it as a message. A script that threw is a failed `tool` step: the head of its output says
  how it ended. Measured on Codex 0.180, 2 such messages and 3 such scripts.
- A thread a Codex call started no longer shows steps of the thread that made the call. Codex begins
  such a thread's file with a copy of that thread's history, and the header says where the thread's
  own records begin, `subagent_history_start_ordinal`. A copy is landed whole and is no step. Before,
  each such thread held a second system prompt and a turn it never ran, ended as aborted. Measured
  on Codex 0.180, 6 threads in 3 sessions, 113 copied lines. An earlier Codex gave a place past the
  file's end for 159 of 384 measured threads, which is one reason its threads are not read.
- A review a person asked for, as `codex review` runs one, is a stream of its session, joined
  through the thread its header names, as a review of a step is. Codex writes what the review's
  thread shows into the file of the thread that asked too, under the same ids. Those lines are
  landed whole and are no step of the asking thread, so the review's commands are steps of the
  review. Measured on Codex 0.180, 2 sessions: 6 such events and 2 such turns.
- Codex 0.180 writes an event for each response of a review, `raw_response_completed`, in the thread
  that asked. It is kept whole and is no step, where each one would have been a notice. Measured on 8
  thread files of that version.
- The index holds 32 flags for a record, where it held 16, for the new `permission` flag. Its schema
  changed, so an index is built again from the landed files on the first pass.
- No model call is written for Codex, since no item names the response it came from. So no token
  metric is derived, and the counts stay on each usage record.
- `codex-local` never collects a session that started inside the storage root, which is a judge
  evaluator's, and asz server judges a Codex session it collected.
- `asz glossary codex/1` gives Codex's words for the model's, and `-terms native` shows them. See the
  [Codex glossary](../adapters/codex-glossary.md).

## Release

- The binaries build with golang.org/x/net 0.62.0, golang.org/x/sys 0.49.0 and golang.org/x/text
  0.43.0, up from 0.58.0, 0.47.0 and 0.41.0, so the release packages no longer carry the x/net
  versions OSV lists for GO-2026-6603, GO-2026-6610, GO-2026-6611, GO-2026-6612, GO-2026-6617,
  GO-2026-6860 and GO-2026-6866. govulncheck finds none of them reachable from asz.
- The release guide no longer has steps for Scoop and winget. No version was submitted to either,
  and none is planned. `publish` no longer prints them as a next step, and `--remove-old` no longer
  waits for a Scoop bucket. A package manager the project is not in yet still needs the PMC's
  agreement first.
- The text `publish` writes for the GitHub release has each paragraph and list item of the
  changelog on one line. A GitHub release draws every line break as a break, so the wrapped lines
  of `changes.md` broke sentences in the middle: 662 times on the 0.6.0 release, and 351, 147 and 88
  times on 0.3.0, 0.4.0 and 0.5.0. The four release pages were written again the same way, and
  only their line breaks changed.

## Pull from another asz

- `asz pull` copies conversations from another asz, to judge and read them here. Each copy is a
  snapshot of the conversation's head, checked against the digests its rounds carry, that never
  changes and expires after `remote_snapshot_ttl`. A pull reuses what the newest valid snapshot here
  holds and fetches the rest, as one archive in ranges that resume where a connection broke. No
  production deployment has been measured: speed, compression and memory at production size are
  unavailable. See [Pull from Another asz](../setup/remote-pull.md).
- `asz pull -list` lists what each remote holds, newest activity first, with filters, pages, and the
  head of the newest copy here.
- `asz view` and `asz server` answer pulls when `remote_server.tokens_file` is set and their root is not
  itself a snapshot: every request on the address then needs a token, the page too, and TLS is served
  from `remote_server.tls`. `asz token create` makes a token. Removing a token's line revokes it
  within five seconds.
- `asz judge -remote-conversation REMOTE/ID[:TAG]` judges a copy, and `-pull` pulls its head first. A
  run lives in the copy it judged and expires with it.
- `asz view` lists the pulled conversations beside the root's own, each title starting with
  `[remote, NAME]`.
- The wire format is [asz.pull](../formats/asz-pull.md), version 1.
