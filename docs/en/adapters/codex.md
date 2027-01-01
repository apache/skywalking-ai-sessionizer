# Codex

How Codex maps onto the [unified conversation model](../concepts-and-designs/unified-conversation-model.md),
what the `codex-local` adapter reads, and what Codex's files cannot supply.

For turning it on, see [Codex](../setup/codex.md). For the words, see the
[Codex glossary](codex-glossary.md).

## Where the data comes from

Codex writes each thread to disk as it runs. The adapter reads those files, as the Claude Code
adapter reads Claude Code's, and needs nothing from Codex: no setting, no hook, no plugin.

A thread is one agent's own line of work, and Codex writes one file for each:

```text
<Codex home>/sessions/<year>/<month>/<day>/rollout-<start time>-<thread id>.jsonl
```

Codex's home is `CODEX_HOME`, or `~/.codex` when that is not set or is empty. The adapter looks in
the same order, after an explicit `source_root`.

Measured on one macOS machine, from real use: 754 thread files holding 167,362 records, written by
Codex 0.145 to 0.174. A person started 164 of the threads: 150 from the editor extension, 9 with
`codex exec` and 5 in the terminal. Codex started the other 590 itself. Codex's code was read where
the files did not say enough, at commit `ad64a55`, and each such point names it.

The adapter reads a thread that Codex 0.180 or a later Codex began. The header names the version,
under `cli_version`, and Codex writes it once, when it begins the file. So a thread an earlier
Codex began is not read, also after a later Codex took it up again. What joins a thread to the
thread that started it was measured on Codex 0.180 only: 24 thread files of 12 sessions, written
by `codex exec`, by Codex in the terminal and by `codex review`. One of those rules is known not to
hold before, see [Threads Codex starts](#threads-codex-starts). A number on this page that names
the 754 files, or a part of them, was measured on Codex 0.145 to 0.174. It describes a record shape
that the Codex 0.180 files hold too. A rule measured on Codex 0.180 says so.

Five things are found and not read. Each is counted, and `asz sources` and `asz collect` say so:

| Found | Why it is not read |
| --- | --- |
| a file Codex compressed, `…jsonl.zst` | Codex compresses a file it has not written for seven days, and removes the plain one. On the measured machine 752 of 754 files were compressed. asz carries no decoder for the format. When a person takes the thread up again, Codex writes the plain file back with the same bytes, and the adapter goes on from where it stopped. |
| a file under `archived_sessions` | a thread a person archived; 112 of the 754 |
| a thread whose session's first thread is not there | A person who archives a conversation moves the thread they started, and the threads it started stay behind. What is left has no prompt and no answer, so a session is collected with its first thread or not at all. Of the 642 measured files that were not archived, 74 were of 19 such sessions, beside 57 sessions that were whole. |
| a thread a Codex before 0.180 began, or whose header names no version that can be read | the rules that join threads were not measured on it, and one is known not to hold. A thread such a thread started is then a thread whose session's first thread is not there. |
| a file whose name or first line is not as measured | see [below](#what-is-read) |

So the adapter collects a thread while its file is plain: from when it starts until seven days after
its last record. A collector that runs every few minutes sees all of a thread. History older than
that, on a machine where asz was not running, is not collected.

```text
not read : codex-local: 640 thread file(s) Codex compressed; it compresses a file not written for seven days, and writes it back when the thread is taken up again
```

Codex keeps a thread's file until it is deleted. The oldest measured file was five months old. A
session retired by `storage.retention.retire_after` is never collected again, its other threads
included, even when Codex resumes it. See [Retirement](../formats/storage-root.md#retirement).
asz warns whenever `codex-local` is enabled and `retire_after` is set.

## What is read

A thread's first line is its header, `session_meta`. It names the thread, under `id`, and the
session the thread belongs to, under `session_id`. A session is the thread a person started and
every thread started under it: the session's id is that thread's id. Of the 585 measured threads
that another thread started and that were not archived, 581 named the thread that started them as
the session, and the other 4 named that thread's own starter, which a person had started.

Where a file lies says nothing about its session. A thread and the thread that started it are often
filed under different days. So the adapter reads every file's first line and groups the files by
the session it names.

A file is taken when its name gives one thread id, its header names the same thread, and the
header's session has the shape of an id. All 754 measured files did. Any other file named as a
thread's is counted and left. The session becomes a directory of the storage root, which is why one
of another shape is refused: it could name a path outside the root.

A file whose first line Codex has not finished writing is read on the next pass. It names no
session yet, and can be a new thread of any. So a pass that met one does not say that any session
was read to its end, and the automatic judge waits. A Codex that was stopped as it made the file
leaves it empty or its first line cut short, and does not repair it. So a file whose first line has
no end and that nothing has written for 10 minutes is counted and left, as a file with another
header is, and holds nothing back. Each pass still reads its first line again.

A file only grows, so it is read by position, and the position is kept across restarts. Each line
is one record:

| Line | Records | Read as |
| --- | --- | --- |
| `session_meta` | 756 | the header, and the system prompt Codex sent |
| `turn_context` | 6,838 | the settings of one turn; kept, and no step |
| `response_item` | 61,698 | what went between Codex and the model: messages, reasoning, tool calls and their results |
| `event_msg` | 81,884 | what Codex reported: a turn beginning and ending, and each item the interface showed |
| `token_usage_record` | 14,456 | what the provider counted for one response |
| `world_state`, `compacted`, `inter_agent_communication_metadata` | 1,730 | kept whole, and no step yet |

A record the adapter does not describe is landed whole, every byte of it, so a later version can
read it without the source. One of a type never measured is a `control.notice` as well, so a type a
new Codex writes is seen and not passed over.

Codex 0.180 was measured later, and on far less: 8 thread files holding 245 records, which
`codex exec` wrote in 4 sessions. They hold one event the 754 files do not,
`raw_response_completed`, 4 times. Codex writes it in the thread that asked for a review, once for
each response of the review, and each of the 4 lies between a call and that call's result. It is
kept whole, and is no step yet. It names the response, and each of the 4 names is also on a
`token_usage_record` of the review's thread. Nothing reads that name yet. No other record of those
files was of a type never measured.

A thread's file holds no name. Codex keeps the names of its threads in an index of its own,
`session_index.jsonl` in its home, and appends a line there each time a thread is named. The last
line that names the thread a person started is the session's name. It lands as an `agent_meta` file
of the main stream, again each time it changes, and the latest one landed is the conversation's
title.

Codex names a thread some time after it starts, and some it never names. Of the 57 measured threads
a person started that were not archived, the index named 47; 9 of the other 10 were runs of
`codex exec`. Codex's own list shows such a thread by what the person first typed: in all 57, the
title Codex's state kept was the text of the first `UserMessage` item with the space around it
removed. So until the index names a session, the adapter names it the same way. It lands the line
that holds that item as an `agent_meta` file too, with the first line of the text as the name, cut
to 60 whole characters: no name of the 570 the index held was longer, and none held a line end. The
name Codex gives later lands after it and takes its place. An input with no text, such as an image
alone, names nothing, and that session has no title.

The session filters match the working directory in the header of the thread a person started, as
[Configuration](../setup/configuration.md#the-codex-adapter) says. A session that started inside
the storage root is never collected, whatever the filters say: `codex`, run as a
[judge](../setup/judge.md#evaluators) evaluator, works in a stage directory there. It is told to
keep no session, and this is the second wall.

## The mapping

| Model | Codex |
| --- | --- |
| Conversation | the session id; supplied, one session is one conversation |
| ExecutionStream | `main` for the thread a person started; a child stream per other thread, named by the thread's id |
| Run | `turn_id`, one turn |
| Talk | what a person sent and the turn it opened |
| `llm.call` | none: no item names the response it came from |
| `message.external` | an `item_completed` whose item is `UserMessage`, in a thread a person started |
| `message.assistant` | a `message` item with `role` `assistant`; and what a tool said to the person, an `item_completed` whose item is `AgentMessage` with `delivery` `async` |
| `thinking` | a `reasoning` item |
| `tool` | `function_call` or `custom_tool_call`, joined to its output by `call_id`; and a call a script made, the item of an `item_completed` whose id starts with `exec-` |
| `agent.call` | the call a `SubAgentActivity` item of kind `started` names |
| `agent.launch_ack` | the result of that call |
| `agent.output` | the started thread's last response |
| `context.injection` | `session_meta`; and an `agent_message` item that is not the answer of a thread this one started |
| `runtime.notification` | an `item_completed` whose item is `SubAgentActivity` of kind `completed`; and an `agent_message` item with the answer of a thread this one started |
| `error.api` | a `task_complete` that carries `error` |
| `control.command` | a command a person ran: an `item_completed` whose item is `CommandExecution` with `source` `user_shell` |
| `control.notice` | `turn_aborted`, and a record of a type never measured |
| `control.permission` | the `message` a model returned in the assistant role, in a thread Codex started to review a step; and the item of a command a person declined |
| `turn.duration` | `duration_ms` of `task_complete` |

### One thing recorded twice

Codex writes most of what happens twice: once as the item it exchanged with the model, a
`response_item`, and once as the item its interface showed, inside an `item_completed` event. Of
the 42,311 measured `item_completed` events, 13,570 show reasoning and 9,345 the agent's message,
each of which a `response_item` also holds. Another 10,506 show a command, and no `response_item`
holds a command: see [Calls a script made](#calls-a-script-made).

One of the two is the step, and the other is landed whole and is no step. The `response_item` is
the step for what the model produced: it carries the item's id and its turn, and a tool call is
joined to its result there. The shown item is the step for what no `response_item` says: what a
person typed, what a command a person ran did, what a tool said to the person, which call started
which thread, and what a call a script made did.

### Calls a script made

A model that works through Codex's `exec` tool does not ask for each command. It writes a script,
and the script runs commands, calls MCP servers, changes files and searches. The `response_item`
holds the script and what it printed, as one `custom_tool_call` and its output. Each call the
script made is in the item the interface showed and nowhere else. Measured on 642 of the files,
132,359 records, beside 7,354 `exec` calls:

| Item | Nested calls | Failed | The call's input | The result's text |
| --- | --- | --- | --- | --- |
| `CommandExecution` | 9,114 | 866 | `command` | `aggregated_output` |
| `FileChange` | 337 | 0 | `changes` | `stdout` |
| `Extension` of kind `web.search` | 285 | not stated | `action` | none |
| `McpToolCall` | 247 | 52 | `arguments` | the text pieces of `result.content` |
| `WebSearch` | 71 | not stated | `action` | none |
| `ImageView` | 25 | not stated | `path` | none |

Codex gives a nested call an id of its own: the tool's name, a hyphen and a random id, so
`exec-` and a UUID (openai/codex `c38deaad`, `code_mode/delegate.rs`). The id is the rule that
tells a nested call from a second copy. All 10,080 measured items with such an id are a call of no
`response_item`. All 794 measured items that repeat a call of the exchange, 681 `McpToolCall` and
113 `Extension` of kind `clock.sleep`, carry that call's own `call_id`, and stay whole.

The item is written once, when the call has ended. So one record is the call and its result: a
`call` part and a `result` part under the item's id, which no two items of a session share. The
step is named by the item's type, the only name Codex records for it. A call to an MCP server is
named by its `tool`, with its `server` beside it.

`status` says how a call ended, `completed` or `failed`, and the result's `failed` is read from it.
Every measured command that failed has an exit code other than 0, and every measured MCP call that
failed has `isError` true. The one measured `DynamicToolCall` stays whole.

A command a person declined has the `status` `declined`. Codex asks a person whether a command may
run when `approvals_reviewer` of the turn is `user`. A person who says no leaves this item: the
command, `source` `agent`, and no output and no exit code, since the command did not run. It is a
`tool` step whose result is `failed`, so a reader does not take a command that never ran for one
that printed nothing, and the event kept in `data` says `declined`. The item is the call and the
decision on it at once. So the same record is a `control.permission` step too, in the thread of
the call, with the text `declined`, and a `decides` relation joins it to the `tool` step as
`exact_unique`: no time is compared, since one record names both. Measured once on Codex 0.180,
in 13 threads: the item was written 16.2 seconds after the `exec` call that asked, that call's
output was `aborted by user after 16.2s`, and a `turn_aborted` followed. An item of another type
with this `status`, and an item with any other `status`, stays whole.

A person who says yes leaves no record. In the one measured approval, on Codex 0.180, the script
took 26.4 seconds and its command 0.7. Two lines lie between the call and its output, the usage
record of the response and the command's own item, and neither says a person was asked.

The result keeps the event whole in `data` beside its text. The exit code, the working directory,
what was found by a search, and the times Codex measured around the call are in no other record.

### How a script ended

The script itself is a call of the exchange, and its output says how it ended. Codex puts a head
before what the script printed: one line that says how it ended, and one with the time it took. The
result's `failed` is read from that head, in the output of `exec` and in the output of `wait`, which
returns what a script that was still running did since. Measured on Codex 0.180:

| The head begins with | Outputs | `failed` |
| --- | --- | --- |
| `Script completed` | 34, one of them of `wait` | false |
| `Script failed`, for a script that threw | 3, one of them of `wait` | true |
| `Script running with cell ID` | 2 | not stated |
| `Script terminated`, read in Codex's code (openai/codex `ad64a55`) and not measured | 0 | not stated |
| no head, for a script a person interrupted: `aborted by user after` and a time | 2 | not stated |

An output does not name its tool, so the head is told by both its lines. A script that completed can
have run a command that failed. That command is a step of its own, with its own `failed`.

### The files a patch changed

A nested `FileChange` names each file a patch changed and what happened to it. A `changes/1`
record is derived from it and travels as a `data` part beside the result, with `captured_by`
`codex` and `basis` `runtime_reported`, joined to the step by the item's id. A view then shows
the files and the lines of a Codex patch as it shows those of any tool. Measured on the 337
items, all `completed`, 490 files, each path absolute:

| `type` | Files | Codex records | The record says |
| --- | --- | --- | --- |
| `update` | 323 | `unified_diff`, and `move_path`, null in all 323 | `modify`, the hunks of the diff, and both sides present with a size and a digest that are `unavailable` |
| `add` | 155 | `content`, the file written | `create`, every line added, and the file's size and digest |
| `delete` | 12 | `content`, the file removed (openai/codex `c38deaad`, `apply-patch`) | `delete`, every line removed, and the size and digest of what was removed |

The diff is read as Codex writes it. It has no file header and ends with a newline. A hunk starts
with `@@ -a,b +c,d @@`, a count left out when it is one, and nothing follows the second `@@`: all
766 measured. Every line starts with `+`, `-` or a space, and every hunk holds the lines its
header counts. A removed line that starts with two hyphens starts with `---`, 3 measured, so a
line is read by its first character and never as a header.

The record is all of an item's files or none. A file with a `move_path`, another `type`, a diff
that is not of this form, or the line git writes for a missing last newline was not measured, and
leaves the step with no record: a record of some of a call's files would read as all of them. A
patch that failed has none either, and none was measured.

Three things Codex does not record. What a file added replaced, so it reads as created. What a
file updated held before and after. And the directory the paths are relative to, so `path` is the
absolute path Codex wrote and the record has no `root`.

Only a patch is recorded so. A file a command changed, with a redirect or an editor run in
place, is in no item: its step is the command, and it has no change record.

Nothing names the `exec` call a nested call ran under, so the step belongs to its turn and to
nothing closer. The order of the lines does not say it either: 895 of the 10,080 were written
while no call waited for its output, for a command that outlived the script that started it.

### A command a person ran

A person runs a command of their own by starting a line with an exclamation mark. Codex runs it
with no model and writes one `CommandExecution` item when it has ended, with the command, what it
printed and its exit code, as for a command a script ran. Two things differ. Its `source` is
`user_shell`, and its id is a random id with no `exec-` before it, so the rule for a nested call
does not find it.

It is a `control.command` step and no `tool` step. A tool step is something the agent asked for,
and a count of an agent's tool calls must not hold what a person did by hand. The step's text is
the command as Codex ran it, the words of `command` in order, and then `aggregated_output`. The
event is kept whole in a `data` part beside them, so the exit code, the working directory and the
time it took are not lost. The message that tells the model what the person ran is in the `user`
role and is landed whole, as every such message is.

Measured on Codex 0.180, in 13 threads: 24 `CommandExecution` items, 1 with `source` `user_shell`
and `status` `completed`, in a turn of its own that holds no model output. The other 23 have an id
that starts with `exec-`. A person's command that failed was not measured. One with a `status`
other than `completed` or `failed` stays whole.

### What a person typed

The message Codex sends the model holds a person's words among text the runtime wrote: the
environment, the page open in the editor, permissions. Nothing on that message tells them apart in
every measured version, so it is landed whole and is no step.

The item the interface showed, `UserMessage`, holds the person's words and nothing else. It is the
`message.external`, and it opens a Talk. In the 57 measured threads a person started that were not
archived, 1,461 of 1,470 turns hold one. All 1,483 such items carry an id, given to no other item
of their file and to no message.

Only a thread a person started is read so, which its header says under `thread_source`. A thread
Codex started holds the same item for what its starter or the runtime sent it: 3,255 of the 4,738
measured outside archived threads are of those. They are no person's words and are no step.

A header that holds no `thread_source` and names no thread that started its thread is read as a
person's too. A client that works through Codex's app server can write such a header. It was
reported for Codex 0.172 to 0.177, where a person's words in such a thread were read as no one's.
It was not measured on Codex 0.180: all 24 measured headers hold a `thread_source`. Every thread
Codex starts by itself names the thread it came from, in all 12 measured, so none is taken for a
person's by this rule.

A text piece is text. An image a person pasted is recorded as a data URL and lands as media: 5
measured. An image given by its path on the person's disk is not read from that disk: the piece is
kept as it came, 182 measured.

### What a tool said to the person

Two tools speak to the person while the agent works, `send_message_to_user_async` and
`request_user_input_async`. Codex shows what they were given as an `AgentMessage` item, and no
message of the exchange holds it. Such an item has `delivery` `async`, and its id is the `call_id`
of the call. It is a `message.assistant` step, and the call stays a `tool` step beside it. Any other
`AgentMessage` item is a second copy of a message, under that message's id, in 60 of 60 measured on
Codex 0.180.

Measured on Codex 0.180, one call of each tool, with `send_message_to_user_async` turned on: the
feature is off by default there. That tool was not there for a script or for an agent a call
started, tried once each.

### Model output without a model call

A `token_usage_record` names the response it counts, under `response_id`. No item names a response.
Only the order of the lines ties an item to one, so no `llm.call` is written, and the agent's text,
reasoning and tools are steps of the run. The usage stays on the record that states it.

Codex counts inside `input_tokens` the tokens read from the cache, `cached_input_tokens`, and the
tokens written to it, `cache_write_input_tokens`. Session Data counts the three apart, so the
landed input is what was neither read nor written, and the three add up to Codex's input. This is
read in Codex's code, where a test holds an input of 100 with 40 read and 60 written and a total
of 110 beside an output of 10. In the files of this machine the written count was 0 in all 14,456
responses, and in 76 of Codex 0.180, so no response with written tokens was measured here.

### Record ids

A record's id is the item's own `id`. No id was given to two items of one file, in 61,698 items.
Two files of one session can hold an item under one id, and only one of them is the item's own.
A thread that another thread started begins with copies of its starter's items. And a thread that
asked for a review holds copies of what the review's thread showed. Each such copy is landed whole
and gives no id, see [Threads Codex starts](#threads-codex-starts). A thread whose header does not
say where its copies end is read as holding none, and assembly then keeps the first copy landed.

A record that is no item has no id: a turn's beginning and end, its settings, and a usage record.
Assembly removes a repeated record by its id, so one of these landed twice, as after a crash between
landing a file and saving its position, is not removed.

### Threads Codex starts

Codex starts a thread of its own for three reasons, and the header says which under `source`: a
model's call, a review of a step, and a review a person asked for.

A model starts an agent with a call, `spawn_agent`. Codex then writes a `SubAgentActivity` item of
kind `started` in the thread that made the call. It names the thread that was started, and its own
id is the call's `call_id`. That one record joins the call to the child's stream with a `starts`
relation. All 10 measured threads a call started are named by one. A thread a call started writes
the same item when it starts one of its own.

The call's own result holds the name of the task and nothing else. It says the thread was started,
and is not what the thread produced, so it is an `agent.launch_ack`. It is told by its shape, the
task's name alone or with the nickname Codex gave the agent, because a result names its call by id
and not by tool. All 10 measured results hold the name alone. The form with the nickname was read
in Codex's code and not measured.

When the started thread's turn is over, Codex writes a second `SubAgentActivity` item in the thread
that started it, of kind `completed`. It names the thread, as the first one does. It is the runtime
telling a thread that its child finished, so it is a `runtime.notification` step, and a `reports`
relation joins it to the child's stream as `exact_unique`. It opens no turn: it lies in the turn
that was waiting. Its id is not a call's, and it names no call. The id is the record's: each of the
6 measured notices has one, given to no other item of its file. So a notice landed twice, as after
a crash, is one step.

Agents talk to each other through an item of the exchange, `agent_message`, with an `author` and a
`recipient`, each an agent's path. The task goes to the started thread so, and what that thread
produced comes back so. No model wrote the item in this form. The runtime put it into the context
of the thread that received it. Its text says what kind of note it is, who sent it and what it
carries.

The note names its author by path and names no thread. Both `SubAgentActivity` notices hold the
path of the started thread's agent, `agent_path`, beside the thread's id. So a thread is given the
threads it started, by path, from the notices of its own file:

- **The answer of a started thread** has an author this thread started, and its text begins with
  `Message Type: FINAL_ANSWER`. It is a second `runtime.notification` step, with the note's text,
  and a `reports` relation joins it to that thread's stream as `exact_unique`. With several agents
  at work, each answer is joined to the thread it came from.
- **A message an agent sent while it worked** begins with `Message Type: MESSAGE`. It is not what
  the agent produced, so it reports nothing. It is a `context.injection` step of the thread that
  received it. Its text names the sender. What it says is encrypted, as a task is: both measured
  messages are so.
- **The task an agent was given**, and a note whose author no notice of the file names, is a
  `context.injection` step too.

The header of the started thread holds the same path, and is not what joins the answer. That file
can appear a pass after the answer was read, and Codex compresses it after seven days. A landed
record is never written again, so an answer read without it would never be joined. Read from the
notices, the answer names its thread at once. Until that thread lands, the answer is an open
reference, `notified_child`, and the relation is made when the thread lands.

A window of a file is read from where its cursor stands, so the notices can lie before the window.
When a window holds a note, the lines before it are read again for the notices. A line Codex
copied from the thread that started this one is passed over, and so is one that names another
thread: each says what another thread started.

A path that names two threads in one file names neither, and such a note joins nothing. None was
measured: Codex refused a second start under a taken path, `agent path ... already exists`, also
after the first agent had ended.

Measured on Codex 0.180, 3 sessions and 6 threads a call started, 3 of them at work at once in one
turn:

| What | Measured |
| --- | --- |
| a `completed` notice for each started thread | 6 of 6, written 1 to 6 milliseconds after the thread's turn ended |
| an answer for each started thread, its author's path in that thread's header | 6 of 6 |
| both notices of the author's path lie before the answer, in the answer's file | 6 of 6 |
| the answer follows its notice within 10 milliseconds | 4 of 6; the other 2 came 1.2 and 1.6 seconds later, after another call of the model, so neither time nor order joins them |
| a task for each started thread | 6 of 6: text that names it, then 184 or 204 bytes only the provider can read |

The task's bytes are the `message` argument of the call that started the thread, byte for byte.
They are not landed in the note, and their size is kept as a `dropped` entry. So the task an agent
was given cannot be read in either thread, and its answer can.

No `result_of` relation joins a child's output to its call. The call's result is an
acknowledgement, and the answer names no call. A reader goes from the call to the child's stream by
`starts`, and from the answer to the same stream by `reports`.

The file of a thread a call started begins with the history of the thread that made the call: that
thread's header, its messages, its calls and their results, and its turn, which the copy ends with
a `turn_aborted`. The started thread's own header says where its own records begin,
`subagent_history_start_ordinal`, a line's place counted from 0. A line after the header and before
that place is a copy. It is landed whole and read as nothing: it is a step of the thread it was
copied from, and that thread's file holds it. Read as a record of the started thread, a copied
header was a second system prompt there, and the copied `turn_aborted` was a turn the thread never
ran. A thread whose header names no such place is read as holding no copy.

The place is not right before Codex 0.180. Of 384 measured threads whose header gave one, written
by Codex 0.145 to 0.174, 159 gave a place past their last line, and 101 of those held a turn of
their own. Read by this rule, each of the 101 would be a thread with no step. It is one reason a
thread an earlier Codex began is not read.

Measured on the same 6 threads:

| What | Measured |
| --- | --- |
| the header names where the thread's own records begin | 6 of 6 |
| lines after the header and before that place | 113, 16 to 24 a thread |
| of those, lines that name a turn | 79, each a turn of the starting thread |
| lines at that place or after | 120, none names a turn of the starting thread |
| the first line at that place | a `thread_settings_applied` event, and the next begins the thread's own turn, 6 of 6 |

A copy carries the time it was copied, not the time of the line it is a copy of. So the copies do
not move the time a started thread's stream begins: all lay within 7 milliseconds of the header.

Codex also starts a thread by itself to review a step before it runs: 580 of the 754 measured
threads. No record of the thread it came from names such a thread. Only its own header names that
thread, and nothing names a call. The collector lands what the header says once more, as an
`agent_meta` file of the review thread's own stream: one record that names the stream and the
stream that started it, and holds the header's `id`, `parent_thread_id` and `thread_source`. Assembly
reads who started a stream from a file of that kind, and takes a stream named only by the one that
started it as joined to the session. So a review thread is a child stream with no `starts`
relation, and it is not reported as a stream nothing names. A thread a call started gets no such
file: the notice of the call names it, and names the call too. The two are told apart by the
header: a thread a call started is an agent's and holds the agent's path, in all 6 measured, and a
thread that names the thread it came from and holds no path is one no call started, in all 6
measured.

A person can ask for a review as well, as `codex review` does. Codex starts a thread for it, whose
header says `{"subagent": "review"}` under `source` and names the thread that asked. No record of
the asking thread names the review's thread, so it is joined as a review of a step is: by what its
header says, landed once more.

While such a review runs, Codex writes what the review's thread shows into the file of the thread
that asked too. Measured on Codex 0.180, in 2 sessions:

| What the asking thread's file holds | Measured |
| --- | --- |
| an `item_completed` event whose `thread_id` is the review's thread | 6: what each review was sent, and its 4 commands |
| of those, events whose item has an id the review thread's own file gives the same item | 6 of 6 |
| a `task_started` whose `turn_id` is the review's turn, and whose `root_turn_id` is the asking thread's turn | 2, one a session |
| an `item_completed` event whose `thread_id` is another thread, in the 20 files of 10 other sessions | 0 of 119 |
| a `task_started` of a thread a person started that names another turn under `root_turn_id`, in those files | 0 of 21 |

Each such line is landed whole and read as nothing: it is a record of the review's thread, and
that thread's file holds it. Read as the asking thread's own, a command was a step of the thread
that did not run it. The asking thread's file is landed first, so its copy also took the id, and
the review's own record of the command was the one removed. The review's turn was a turn of the
asking thread with nothing in it. An event that names no thread is read as its file's own. The
rule for `task_started` is applied only in a thread no thread started: a turn of a thread another
thread started names another turn in the thread's own file, in all 11 turns of 10 such threads.

A thread that asked for a review holds no input of a person, and its one turn holds what the
review found. Codex names such a session by what the review was sent, as its own list does, and so
does the adapter.

Each turn of a review thread is one review. The model there answers with an object that says
whether the step may run, and that message of the exchange is read as a `control.permission` step
of the review's stream: 4,087 of 4,113 measured turns, of the 558 such threads among the 642 files,
hold one, 4,078 that allow and 9 that deny, and the other 26 turns hold no answer. The step's text
is the answer as Codex wrote it. The message is what the reviewer returned too, so it stays a
record from the agent. It is shown once, as the decision, and not as a `message.assistant` beside
it. The last one of a review thread is that stream's `agent.output`, as the last response of any
child stream is. The interface shows the same answer in an item of its own, with the same text in
all 4,087 turns. That item is a second copy, as in any other thread, and is landed whole. An
outcome other than `allow` and `deny` was not measured, and an answer that carries one is a
`message.assistant` and decides nothing.

The request a review answers names no call, so nothing in the files joins a decision to the step it
was about. Assembly joins them by time, with a `decides` relation of quality `strong_inference`: the
call is the one of the thread that started the review that was written before the review's turn
began and had no result yet when the review answered. Of the 3,599 decisions in the sessions that
are collected, 3,585 have exactly one such call, 14 have none, and none has several. Each of the 14
is an open `decided_step` reference. The other 488 measured decisions are in sessions whose first
thread is archived, which are not collected. The calls joined are 3,387 `exec`, 195 `js` and 3
`wait`. One call can be the target of several decisions, since an `exec` runs a script and each
command in it can be reviewed: 2,643 calls have one decision and 392 have more, up to 11. Which
command of the script a decision was about is not joined.

A call written while the review ran is not what the review was asked about. A script can return
and leave a command running. Codex reviews that command when no call waits, and the next call of
the thread is written before the review answers. One of the 14 is so: a `wait` was written 621
milliseconds after the review's turn began, and it had no result yet when the review answered. A
review took under 5 seconds in 3,160 of the 3,586 decisions with a call open when they were made,
and under 30 seconds in all of them.

### A turn an error ended

A turn that an error ended is reported by `task_complete`, as a turn that finished is, with the
error beside the turn's measure: 48 of 6,672 measured, for a provider that was overloaded (25), a
usage limit (11) and others (12). No `turn_aborted` follows one. The record is an `error.api`. Its
measure is on the same record and is no `turn.duration` of its own. The step's text is the error's
`message`, where the error holds one as text. An error of another shape is a step with no text,
and the event is landed beside it either way. No turn of the Codex 0.180 files ended so.

### Reasoning

The provider returns a thought encrypted. Codex keeps those bytes to hand them back, and no reader
can use them, so they are not landed: the record's `dropped` names their size, with the reason
`provider_encrypted`. Beside the thought the provider returns a summary in plain words for some:
2,157 of 16,193 measured. Each piece of a summary is a `thinking` step. A thought with no summary
is one `thinking` step whose content is `unavailable`.

### The system prompt

The header holds the system prompt Codex sent, and is named `system_prompt`, so a server can
[withhold](../formats/asz-view.md#withholding) it. A turn's settings can add instructions for the
model, in 2,456 of 6,838 measured, and are named so too. A record landed whole is named for the
system prompt and for the tool schemas as well, since it could hold either.

## What this adapter cannot supply

| Not supplied | Why |
| --- | --- |
| a compressed or an archived thread, and the threads an archived one started | not read; see [above](#where-the-data-comes-from) |
| model calls | no item names its response; see [above](#model-output-without-a-model-call) |
| a token metric | asz derives `agent.token.usage` from model calls, and none is written. The counts are landed on each usage record. |
| the thought itself | encrypted; only a summary is read, when there is one |
| the call that started a review thread | no record names it; the thread that started it is read from the review thread's own header |
| a child's result joined to its call | the `agent_message` that carries it names no call. It is joined to the child's stream, as the call is |
| the task an agent was given, and what it sent while it worked | the provider encrypted it, in the call and in the note that carries it; the note holds its size |
| context epochs | `compacted` and `compaction` are landed whole, so a stream is one epoch |
| an interruption as a step | `turn_aborted` lands as a notice |
| a person's approval of a step | no record is written; see [above](#calls-a-script-made). Only a refusal is a `control.permission` step, so a count of what a person decided holds no approval |
| the call a review decided on, by an identifier | no record names it; a `decides` relation joins it by time, as an inference |
| the command of a script a review decided on | the decision is joined to the call that ran the script, not to the command |
| an image given by its path | the person's disk is not read |
| which files a command changed | only a patch names its files; see [above](#the-files-a-patch-changed). A patch asked for outside a script, by an `apply_patch` call of the exchange, holds its text and is not decoded: none is in the 642 files |
| the `exec` call a nested call ran under | no record names it; see [above](#calls-a-script-made) |
| whether a call of the exchange failed, unless it ran a script | the item that says so, with the call's own id, is landed whole; the output does not state it. A script's output does; see [above](#how-a-script-ended) |
| how long a call of the exchange took | the same item says so and is landed whole; the head of a script's output states it, and is kept in the result's text |
| a thread Codex before 0.180 began | not read, and counted; see [above](#where-the-data-comes-from) |
| what was not measured | Codex's code holds an older way of writing a thread's history, an older set of agent tools, and a second file name for a thread a person took back. None was on the measured machine, so none is read. A file with that name is counted. |
