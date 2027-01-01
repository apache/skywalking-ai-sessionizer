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

package codex

import "github.com/apache/skywalking-ai-sessionizer/pkg/model"

// glossary is what Codex calls the things the model names.
//
// It lives beside the code that reads them, so a rename in the store is made in
// both places at once. A test checks that the model's whole vocabulary is
// accounted for. An empty Native says Codex has no word for something, or that
// this adapter does not read it yet, which is more useful than a plausible one
// that sends a reader looking for a field that is not there.
//
// Three words here mean something different from what a reader might expect.
// Codex's "thread" is one agent's own line of work, which is a stream here.
// Its "turn" is a run, and its events call the same thing a task. And its
// "session" is every thread under the one a person started, which is a
// session here too, and a conversation.
var glossary = model.NewGlossary(Dialect,
	// ---- the roles a record plays ----
	model.Term{Unified: model.RoleID, Native: "id", Where: "a response item, and the item of item_completed",
		Note: "a record that is no item has none"},
	model.Term{Unified: model.RoleParent, Note: "no equivalent: an item names no item before it"},
	model.Term{Unified: model.RoleCall, Note: "no equivalent: token_usage_record names the response it counts under response_id, and no item names a response"},
	model.Term{Unified: model.RoleBatch, Note: "no equivalent: threads started together share only their turn"},
	model.Term{Unified: model.RoleContinues, Note: "not read: a compaction is landed whole and is no step"},
	model.Term{Unified: model.RoleChild, Native: "agent_thread_id", Where: "item_completed, item SubAgentActivity of kind started",
		Note: "also in the name of the thread's file"},
	model.Term{Unified: model.RoleTime, Native: "timestamp", Where: "every record",
		Note: "line order is the order"},
	model.Term{Unified: model.RoleModel, Native: "model", Where: "token_usage_record",
		Note: "on 23 of 14,456 measured; turn_context names the model of a turn and is not read for it"},
	model.Term{Unified: model.RoleTrigger, Note: "derived: an item_completed whose item is UserMessage, in a thread a person started"},

	// ---- structure ----
	model.Term{Unified: model.KindConversation, Native: "session_id", Where: "session_meta, the first line of a thread's file",
		Note: "one session is one conversation; its title is thread_name in session_index.jsonl, the latest for the thread a person started, and until there is one the first line of what the person first typed"},
	model.Term{Unified: model.KindSegment, Note: "an activity window"},
	model.Term{Unified: model.KindSession, Native: "session", Where: "session_id in the header of each of its threads",
		Note: "the id of the thread a person started; its files lie under any day, and only the header groups them"},
	model.Term{Unified: model.KindStream, Native: "thread", Where: "sessions/<year>/<month>/<day>/rollout-<time>-<thread id>.jsonl",
		Note: "the main stream is the thread whose id is the session's"},
	model.Term{Unified: model.KindEpoch, Note: "not read: a compaction is landed whole, so a stream is one epoch"},
	model.Term{Unified: model.KindTalk, Note: "one readable interaction: what a person sent and the turn it opened"},
	model.Term{Unified: model.KindRun, Native: "turn_id", Where: "task_started, task_complete, turn_aborted, turn_context, token_usage_record, item_completed, and each item under internal_chat_message_metadata_passthrough",
		Note: "Codex calls it a turn, and a task in the names of its events"},

	// ---- steps ----
	model.Term{Unified: model.KindMessageExternal, Native: "UserMessage", Where: "the item of item_completed, in a thread a person started",
		Note: "the message Codex sent the model holds the same words among text the runtime wrote, and is landed whole"},
	model.Term{Unified: model.KindMessageAssistant, Native: "message, role assistant", Where: "response_item",
		Note: "also the AgentMessage item of an item_completed whose delivery is async: what a tool said to the person while the agent worked"},
	model.Term{Unified: model.KindMessageSynthetic, Note: "not read: no measured message is marked as written by Codex itself"},
	model.Term{Unified: model.KindContextInjection, Native: "session_meta", Where: "the first line of a thread's file",
		Note: "the system prompt Codex sent; also an agent_message that is not the answer of a thread this one started, as the task an agent was given and what an agent sent while it worked; " +
			"a message in the user or the developer role is landed whole and is no step"},
	model.Term{Unified: model.KindLLMCall, Note: "no equivalent: Codex records what the model said and not which response said it"},
	model.Term{Unified: model.KindThinking, Native: "reasoning", Where: "response_item",
		Note: "its summary; the thought itself is encrypted and not landed, and one with no summary is unavailable"},
	model.Term{Unified: model.KindTool, Native: "function_call, custom_tool_call", Where: "response_item",
		Note: "joined to its function_call_output or custom_tool_call_output by call_id; a call a script made inside exec " +
			"is the item of an item_completed whose id starts with exec-, the call and its result at once"},
	model.Term{Unified: model.KindAgentCall, Native: "SubAgentActivity, kind started", Where: "the item of item_completed",
		Note: "its id is the call_id of the call that started the thread, spawn_agent in all 10 measured"},
	model.Term{Unified: model.KindAgentLaunchAck, Native: "task_name", Where: "the function_call_output of the call that started a thread",
		Note: "told by its shape: the name alone, or the name and nickname"},
	model.Term{Unified: model.KindAgentOutput, Note: "derived from a thread's last response; the agent_message that carries it to the thread that started it is a runtime.notification step there"},
	model.Term{Unified: model.KindRuntimeNotification, Native: "SubAgentActivity, kind completed", Where: "the item of item_completed",
		Note: "written in the thread that started another, when that one's turn is over; it names the thread. " +
			"Also the agent_message with a started thread's answer, which names the thread by its agent's path"},
	model.Term{Unified: model.KindEpochBoundary, Note: "not read: compacted and compaction are landed whole"},
	model.Term{Unified: model.KindEpochSummary, Note: "not read: compacted and compaction are landed whole"},
	model.Term{Unified: model.KindHistoryChange, Note: "never: Codex records no model request, so no call's history is compared"},
	model.Term{Unified: model.KindErrorAPI, Native: "task_complete, with error", Where: "event_msg",
		Note: "a turn an error ended; its measure is on the same record and is no step of its own"},
	model.Term{Unified: model.KindControlInterrupt, Note: "not read: turn_aborted lands as a notice"},
	model.Term{Unified: model.KindControlPermission, Native: "message, in a thread started to review a step", Where: "a response_item in the assistant role",
		Note: "what the review decided, allow or deny; a decides relation joins it to the call it was about. " +
			"Also the CommandExecution item of a command a person declined, whose status is declined"},
	model.Term{Unified: model.KindControlCommand, Native: "CommandExecution, source user_shell", Where: "the item of item_completed",
		Note: "a command a person ran with an exclamation mark, and what it printed; no tool step, so no count of the agent's calls holds it"},
	model.Term{Unified: model.KindTurnDuration, Native: "duration_ms", Where: "task_complete",
		Note: "5 of 6,672 measured hold none"},
	model.Term{Unified: model.KindControlNotice, Native: "turn_aborted", Where: "event_msg",
		Note: "also a record of a type this adapter has never measured"},

	// ---- relations ----
	model.Term{Unified: model.RelStarts, Native: "agent_thread_id", Where: "item_completed, item SubAgentActivity of kind started",
		Note: "a thread Codex starts by itself to review a step is named by no record of the thread it came from"},
	model.Term{Unified: model.RelReports, Note: "derived: the notice that a thread ended names the thread, and the note with its answer names its agent's path, which the notices hold beside the thread's id, so the join is exact"},
	model.Term{Unified: model.RelEndsWith, Note: "derived from a thread's last response"},
	model.Term{Unified: model.RelResultOf, Native: "call_id", Where: "function_call_output and custom_tool_call_output",
		Note: "what a started thread produced is not joined to the call that started it: that call's result only says the thread started"},
	model.Term{Unified: model.RelFollows, Note: "derived from line order"},
	model.Term{Unified: model.RelSummarizes, Note: "not read"},
	model.Term{Unified: model.RelInSegment, Note: "derived"},
	model.Term{Unified: model.RelRetries, Note: "not read: task_started says what began a turn under turn_attribution, a retry among them, and is landed as it came"},
	model.Term{Unified: model.RelCancels, Note: "not read"},
	model.Term{Unified: model.RelInputOf, Note: "no equivalent: Codex records no model request"},
	model.Term{Unified: model.RelDecides, Note: "derived: no record names the call a review decided on; it is the one call of the thread that started the review that was waiting for its result when the review answered. " +
		"A command a person declined is joined exactly: its item is the call and the decision"},

	// ---- qualification; all derived, none of it in the store ----
	model.Term{Unified: model.ExactUnique, Note: "one call_id on both records, or one thread id on the notice and in the file's name"},
	model.Term{Unified: model.ExactAmbiguous, Note: "derived"},
	model.Term{Unified: model.StrongInference, Note: "derived"},
	model.Term{Unified: model.WeakInference, Note: "derived"},
	model.Term{Unified: model.Unresolved, Note: "derived"},
	model.Term{Unified: model.Conflict, Note: "derived"},

	// ---- what a part holds ----
	model.Term{Unified: model.ContentAvailable, Note: "what Codex wrote is landed as it is"},
	model.Term{Unified: model.ContentRedacted, Note: "no equivalent"},
	model.Term{Unified: model.ContentOmitted, Note: "no equivalent"},
	model.Term{Unified: model.ContentHashOnly, Note: "no equivalent"},
	model.Term{Unified: model.ContentSizeOnly, Note: "no equivalent: an encrypted thought's size is in the record's dropped entry, and no part stands for it"},
	model.Term{Unified: model.ContentTruncated, Note: "not read"},
	model.Term{Unified: model.ContentTooLarge, Note: "no equivalent: asz omits a payload whose record alone is larger than a landed file's byte budget"},
	model.Term{Unified: model.ContentRemoved, Note: "no equivalent: asz removes the payloads of a conversation idle longer than storage.retention.metadata_only_after from its own root"},
	model.Term{Unified: model.ContentUnavailable, Native: "encrypted_content", Where: "a reasoning item with no summary",
		Note: "14,036 of 16,193 measured"},

	// ---- what began a turn ----
	model.Term{Unified: model.TriggerExternal, Native: "UserMessage", Where: "the item of item_completed, in a thread a person started"},
	model.Term{Unified: model.TriggerNotification, Note: "derived: an item_completed whose item is SubAgentActivity of kind completed, and an agent_message with the answer of a thread this one started"},
	model.Term{Unified: model.TriggerUnknown, Note: "derived"},

	model.Term{Unified: model.ClassTurnCall, Note: "no equivalent: Codex records no model request, so no call's history is compared"},
	model.Term{Unified: model.ClassInternalCall, Note: "no equivalent: Codex records no model request, so no call's history is compared"},
)

// Glossary is what this runtime calls the things the model names.
func Glossary() *model.Glossary { return glossary }
