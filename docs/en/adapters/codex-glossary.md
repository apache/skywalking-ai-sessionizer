# Codex Glossary

What Codex calls the things the [project glossary](../concepts-and-designs/glossary.md) names, and
where each one appears in the files it writes.

The dialect is **`codex/1`**. That names the vocabulary, not the adapter: `codex-local` says how
records were acquired, the dialect says how they are read.

Three words here mean something other than what a reader might expect. Codex's **thread** is one
agent's own line of work, which is a stream here. Its **turn** is a Run, and its events call the same
thing a **task**. And its **session** is every thread under the one a person started, which is a
session here too, and a conversation.

The tables below are copied from what `asz glossary codex/1` prints. The command reads the adapter's
own declarations, so where this page and the command differ, the command is right.

```sh
asz glossary codex/1                this table
asz conversation ID                 talk · run · tool
asz conversation -terms native ID   talk · turn_id · function_call, custom_tool_call
asz conversation -terms both ID     run  (turn_id)
```

**67 terms: 25 that Codex names, 42 this project derives.**

---

## Named by Codex

Each row says where the thing is recorded.

| Model | Codex | Where | Note |
| --- | --- | --- | --- |
| `agent.call` | `SubAgentActivity, kind started` | the item of item_completed | its id is the call_id of the call that started the thread, spawn_agent in all 10 measured |
| `agent.launch_ack` | `task_name` | the function_call_output of the call that started a thread | told by its shape: the name alone, or the name and nickname |
| `child` | `agent_thread_id` | item_completed, item SubAgentActivity of kind started | also in the name of the thread's file |
| `context.injection` | `session_meta` | the first line of a thread's file | the system prompt Codex sent; also an agent_message that is not the answer of a thread this one started, as the task an agent was given and what an agent sent while it worked; a message in the user or the developer role is landed whole and is no step |
| `control.command` | `CommandExecution, source user_shell` | the item of item_completed | a command a person ran with an exclamation mark, and what it printed; no tool step, so no count of the agent's calls holds it |
| `control.notice` | `turn_aborted` | event_msg | also a record of a type this adapter has never measured |
| `control.permission` | `message, in a thread started to review a step` | a response_item in the assistant role | what the review decided, allow or deny; a decides relation joins it to the call it was about. Also the CommandExecution item of a command a person declined, whose status is declined |
| `conversation` | `session_id` | session_meta, the first line of a thread's file | one session is one conversation; its title is thread_name in session_index.jsonl, the latest for the thread a person started, and until there is one the first line of what the person first typed |
| `error.api` | `task_complete, with error` | event_msg | a turn an error ended; its measure is on the same record and is no step of its own |
| `external` | `UserMessage` | the item of item_completed, in a thread a person started |  |
| `id` | `id` | a response item, and the item of item_completed | a record that is no item has none |
| `message.assistant` | `message, role assistant` | response_item | also the AgentMessage item of an item_completed whose delivery is async: what a tool said to the person while the agent worked |
| `message.external` | `UserMessage` | the item of item_completed, in a thread a person started | the message Codex sent the model holds the same words among text the runtime wrote, and is landed whole |
| `model` | `model` | token_usage_record | on 23 of 14,456 measured; turn_context names the model of a turn and is not read for it |
| `result_of` | `call_id` | function_call_output and custom_tool_call_output | what a started thread produced is not joined to the call that started it: that call's result only says the thread started |
| `run` | `turn_id` | task_started, task_complete, turn_aborted, turn_context, token_usage_record, item_completed, and each item under internal_chat_message_metadata_passthrough | Codex calls it a turn, and a task in the names of its events |
| `runtime.notification` | `SubAgentActivity, kind completed` | the item of item_completed | written in the thread that started another, when that one's turn is over; it names the thread. Also the agent_message with a started thread's answer, which names the thread by its agent's path |
| `session` | `session` | session_id in the header of each of its threads | the id of the thread a person started; its files lie under any day, and only the header groups them |
| `starts` | `agent_thread_id` | item_completed, item SubAgentActivity of kind started | a thread Codex starts by itself to review a step is named by no record of the thread it came from |
| `stream` | `thread` | sessions/<year>/<month>/<day>/rollout-<time>-<thread id>.jsonl | the main stream is the thread whose id is the session's |
| `thinking` | `reasoning` | response_item | its summary; the thought itself is encrypted and not landed, and one with no summary is unavailable |
| `time` | `timestamp` | every record | line order is the order |
| `tool` | `function_call, custom_tool_call` | response_item | joined to its function_call_output or custom_tool_call_output by call_id; a call a script made inside exec is the item of an item_completed whose id starts with exec-, the call and its result at once |
| `turn.duration` | `duration_ms` | task_complete | 5 of 6,672 measured hold none |
| `unavailable` | `encrypted_content` | a reasoning item with no summary | 14,036 of 16,193 measured |

---

## Derived by this project

Nothing in the files carries these, or this adapter does not read what does. They are what assembly
works out from the evidence above, and saying so is more useful than a plausible name that would send
a reader looking for a field that is not there. A note that starts "not read" names something Codex
does record, which is landed as it came and is no step yet.

| Model | Codex | Where | Note |
| --- | --- | --- | --- |
| `agent.output` | — | derived here | derived from a thread's last response; the agent_message that carries it to the thread that started it is a runtime.notification step there |
| `available` | — | derived here | what Codex wrote is landed as it is |
| `batch` | — | derived here | no equivalent: threads started together share only their turn |
| `call` | — | derived here | no equivalent: token_usage_record names the response it counts under response_id, and no item names a response |
| `cancels` | — | derived here | not read |
| `conflict` | — | derived here | derived |
| `continues` | — | derived here | not read: a compaction is landed whole and is no step |
| `control.interrupt` | — | derived here | not read: turn_aborted lands as a notice |
| `decides` | — | derived here | derived: no record names the call a review decided on; it is the one call of the thread that started the review that was waiting for its result when the review answered. A command a person declined is joined exactly: its item is the call and the decision |
| `ends_with` | — | derived here | derived from a thread's last response |
| `epoch` | — | derived here | not read: a compaction is landed whole, so a stream is one epoch |
| `epoch.boundary` | — | derived here | not read: compacted and compaction are landed whole |
| `epoch.summary` | — | derived here | not read: compacted and compaction are landed whole |
| `exact_ambiguous` | — | derived here | derived |
| `exact_unique` | — | derived here | one call_id on both records, or one thread id on the notice and in the file's name |
| `follows` | — | derived here | derived from line order |
| `hash_only` | — | derived here | no equivalent |
| `history.change` | — | derived here | never: Codex records no model request, so no call's history is compared |
| `in_segment` | — | derived here | derived |
| `input_of` | — | derived here | no equivalent: Codex records no model request |
| `internal_call` | — | derived here | no equivalent: Codex records no model request, so no call's history is compared |
| `llm.call` | — | derived here | no equivalent: Codex records what the model said and not which response said it |
| `message.synthetic` | — | derived here | not read: no measured message is marked as written by Codex itself |
| `notification` | — | derived here | derived: an item_completed whose item is SubAgentActivity of kind completed, and an agent_message with the answer of a thread this one started |
| `omitted` | — | derived here | no equivalent |
| `parent` | — | derived here | no equivalent: an item names no item before it |
| `redacted` | — | derived here | no equivalent |
| `removed` | — | derived here | no equivalent: asz removes the payloads of a conversation idle longer than storage.retention.metadata_only_after from its own root |
| `reports` | — | derived here | derived: the notice that a thread ended names the thread, and the note with its answer names its agent's path, which the notices hold beside the thread's id, so the join is exact |
| `retries` | — | derived here | not read: task_started says what began a turn under turn_attribution, a retry among them, and is landed as it came |
| `segment` | — | derived here | an activity window |
| `size_only` | — | derived here | no equivalent: an encrypted thought's size is in the record's dropped entry, and no part stands for it |
| `strong_inference` | — | derived here | derived |
| `summarizes` | — | derived here | not read |
| `talk` | — | derived here | one readable interaction: what a person sent and the turn it opened |
| `too_large` | — | derived here | no equivalent: asz omits a payload whose record alone is larger than a landed file's byte budget |
| `trigger` | — | derived here | derived: an item_completed whose item is UserMessage, in a thread a person started |
| `truncated` | — | derived here | not read |
| `turn_call` | — | derived here | no equivalent: Codex records no model request, so no call's history is compared |
| `unknown` | — | derived here | derived |
| `unresolved` | — | derived here | derived |
| `weak_inference` | — | derived here | derived |
