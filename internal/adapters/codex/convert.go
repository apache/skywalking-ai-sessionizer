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

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// envelope is what every line of a thread's file carries around its payload.
// It also carries an ordinal, which is not read: it was the line's place in
// the file counted from 0, in every record measured, and Ord holds that.
type envelope struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// payload is the part of a record the dialect reads. Fields of different
// record types share it. A field that holds different shapes in different
// record types is kept as it came and read where its type is known: summary
// is a list in a reasoning record and a word in a turn's settings, and a
// field decoded as one of them would fail every record of the other.
type payload struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Role string `json:"role"`

	TurnID string `json:"turn_id"`
	// ThreadID is the thread an event names as the one it happened in, and
	// RootTurnID the turn a turn says it runs under.
	ThreadID    string `json:"thread_id"`
	RootTurnID  string `json:"root_turn_id"`
	Passthrough struct {
		TurnID string `json:"turn_id"`
	} `json:"internal_chat_message_metadata_passthrough"`

	Content          json.RawMessage `json:"content"`
	Summary          json.RawMessage `json:"summary"`
	EncryptedContent json.RawMessage `json:"encrypted_content"`

	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Author    string          `json:"author"`
	Namespace string          `json:"namespace"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Output    json.RawMessage `json:"output"`

	Model string          `json:"model"`
	Usage json.RawMessage `json:"usage"`

	DurationMs json.RawMessage `json:"duration_ms"`
	Error      json.RawMessage `json:"error"`
	Item       json.RawMessage `json:"item"`

	ParentThread      string          `json:"parent_thread_id"`
	DynamicTools      json.RawMessage `json:"dynamic_tools"`
	CollaborationMode json.RawMessage `json:"collaboration_mode"`
}

// mcpNamespace starts the namespace of a tool an MCP server gives: Codex
// names it "mcp__" and the server's name (codex-mcp, openai/codex 16dc7ef).
const mcpNamespace = "mcp__"

// inputItem is the item the interface shows for what was sent to a thread,
// and originPerson is what a header says started a thread a person started.
// startItem is the item for what happened to a thread a call started,
// startKind is the one that says it was started, and endKind the one that
// says it ended.
const (
	inputItem    = "UserMessage"
	originPerson = "user"
	startItem    = "SubAgentActivity"
	startKind    = "started"
	endKind      = "completed"
)

// noteItem is the item for a note one agent sent another, and the types of
// its pieces: text, and content only the provider can read.
const (
	noteItem      = "agent_message"
	noteText      = "input_text"
	noteEncrypted = "encrypted_content"
	flagInjected  = "injected"
)

// noteAnswer is how the text of a note begins when it carries what an agent
// produced (inter_agent_completion_message.rs, openai/codex ad64a55). A task
// and a message sent while the agent works begin with a word of their own.
const noteAnswer = "Message Type: FINAL_ANSWER\n"

// saidItem is the item for something the agent said to the person, and
// deliveryAsync is how it is marked when a tool sent it.
const (
	saidItem      = "AgentMessage"
	deliveryAsync = "async"
)

// answerOutput is the type of a piece of text in a message the model
// returned. originReview is what a header says started a thread Codex
// started by itself to review a step. The two words are the ones a review
// decides with.
const (
	answerOutput = "output_text"
	originReview = "guardian_review"
	outcomeAllow = "allow"
	outcomeDeny  = "deny"
)

// nestedPrefix starts the id of a call a script made. A model that works
// through Codex's exec tool writes a script, and Codex gives each call the
// script makes the tool's name, a hyphen and a random id (code_mode/
// delegate.rs, openai/codex c38deaad). The id tells such a call from one of
// the exchange: all 10,080 measured items with an id of this form are a
// call of no item of the exchange, and all 794 measured items that repeat a
// call of the exchange carry that call's own id, which starts otherwise.
const nestedPrefix = "exec-"

// commandItem is the item for a command Codex ran, and sourcePerson the word
// it gives for one a person asked for. A person runs a command of their own
// by starting a line with an exclamation mark. Codex runs it with no model,
// shows it as it shows a command of a script, and says so in the item's
// source. Its id is a random id with no prefix, so the rule for a call a
// script made does not find it: the 1 measured, in 13 threads of Codex
// 0.180, among 24 commands, the other 23 with an id of a script's call.
const (
	commandItem  = "CommandExecution"
	sourcePerson = "user_shell"
	flagCommand  = "command"
	// flagPermission marks a record that says what was decided on whether
	// a step may run.
	flagPermission = "permission"
)

// The words an item gives for how its call ended, searchKind, the kind of
// the item a later Codex shows for a search, and changeItem, the item for a
// patch Codex applied.
const (
	statusCompleted = "completed"
	statusFailed    = "failed"
	statusDeclined  = "declined"
	searchKind      = "web.search"
	changeItem      = "FileChange"
)

// The record types this dialect has measured and does not describe yet. Each
// is kept whole. They are named so that a type first met later is told apart
// from them: that one is a notice, and these are not.
var (
	laterRecords = map[string]bool{
		// The model's view of the workspace, a compaction, and a note
		// between two agents.
		"world_state": true, "compacted": true, "inter_agent_communication_metadata": true,
	}
	laterItems = map[string]bool{
		"compaction": true, "tool_search_call": true,
		"tool_search_output": true, "additional_tools": true, "configuration_update": true,
	}
	laterEvents = map[string]bool{
		// item_completed is what the interface showed, a second copy of
		// what the items already say, but for what convertShown reads.
		// token_count repeats the usage record.
		"item_completed": true, "token_count": true, "thread_settings_applied": true,
		// Codex 0.180 writes this in the thread that asked for a review,
		// once for each response of the review: 4 in the 8 files measured
		// of that version, each while one call waited for its result. Left
		// unnamed, every review put a notice in the thread that asked.
		"raw_response_completed": true,
	}
)

// Convert turns one line of a thread's file into a Session Data record.
//
// This is the only function that reads Codex's shape. Everything above it
// sees parts and role names.
//
// It describes what the model produced and what its tools returned: the
// model's text, its reasoning, a tool call and its result, the usage of a
// response, and the start and the end of a turn. Measured over 754 files and
// 167,362 records, written by Codex 0.145 to 0.174.
//
// A call a script made is read from the event the interface showed, see
// convertNested: the exchange holds the script and not its calls. So is what
// a person typed, see convertInput. The message Codex sent the model holds
// the same words among text the runtime wrote itself, so a message in the
// user or the developer role is kept whole and named for the system prompt,
// which a developer message can carry.
//
// Three choices are worth knowing:
//
//   - A record's id is the item's own id. No id was given to two items of one
//     file, in 61,698 items. A thread another thread started begins with
//     copies of its parent's items under their ids, 304 of them. Where the
//     header says where the copies end, a copy is kept whole and gives no
//     id, see copyOf. Where it does not, the index keeps the first copy
//     landed. A record that is not an item has no id.
//   - Nothing is grouped into a provider call. A usage record names the
//     response it counts, and no item names a response, so only the order of
//     the lines ties an item to one. A record names no call, and the usage is
//     on the record that states it.
//   - A tool's input is the string Codex recorded. For a function it is JSON
//     inside a string, in all 2,082 measured, and the JSON is what the part
//     holds. For a custom tool it is a script or a patch, and stays a string.
func Convert(src Source, ord, off uint64, raw []byte) *sessiondata.Record {
	sum := sha256.Sum256(raw)
	rec := &sessiondata.Record{
		Ord: ord, Off: off,
		Sha:   hex.EncodeToString(sum[:])[:12],
		Bytes: len(raw),
		From:  sessiondata.FromRuntime,
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// A line that will not parse is still evidence, and it is kept whole.
		// It could hold anything, so it is named for what a reader may
		// withhold.
		rec.Flags = withheld()
		rec.Parts = []sessiondata.Part{rawPart(raw, "the record is not valid JSON")}
		return rec
	}
	rec.Time = env.Timestamp
	if src.copied(ord) {
		copyOf(rec, raw)
		return rec
	}
	var p payload
	if len(env.Payload) == 0 || json.Unmarshal(env.Payload, &p) != nil {
		unknown(rec, raw, "the record has no payload this dialect can read")
		return rec
	}

	switch env.Type {
	case "session_meta":
		convertHeader(rec, src, &p, env.Payload)
	case "turn_context":
		convertSettings(rec, &p, env.Payload)
	case "token_usage_record":
		convertUsage(rec, &p, env.Payload)
	case "event_msg":
		convertEvent(rec, src, &p, env.Payload, raw)
	case "response_item":
		convertItem(rec, src, &p, raw)
	default:
		undescribed(rec, raw, laterRecords, "record type", env.Type)
	}
	return rec
}

// nameRecord is the record that names a session. It carries the name as the
// conversation's title and the line the name was read from as it came, and
// no id: the title is found by its name, and the latest one landed is the
// conversation's.
func nameRecord(raw []byte, name string) *sessiondata.Record {
	sum := sha256.Sum256(raw)
	return &sessiondata.Record{
		Ord: 1, Sha: hex.EncodeToString(sum[:])[:12], Bytes: len(raw),
		From: sessiondata.FromRuntime, Label: name,
		Parts: []sessiondata.Part{dataPart(raw)},
	}
}

// starterRecord is the record that says which thread started a thread no
// call started, and the bytes it holds. It names the thread's own stream as the
// child and the stream of the thread its header names as the one that
// started it. It holds those two facts and what the header calls the
// thread's source, under the header's own names, and nothing else of the
// header: the header is the first line of the thread's transcript, and holds
// the system prompt.
//
// It carries no time. The header's time is on the header.
func starterRecord(src Source) (*sessiondata.Record, []byte) {
	said, _ := json.Marshal(struct {
		ID     string `json:"id"`
		Parent string `json:"parent_thread_id"`
		Origin string `json:"thread_source"`
	}{src.Thread, src.Parent, src.Origin})
	sum := sha256.Sum256(said)
	return &sessiondata.Record{
		Ord: 1, Sha: hex.EncodeToString(sum[:])[:12], Bytes: len(said),
		From:  sessiondata.FromRuntime,
		Child: src.Stream, StartedBy: streamOf(src.Session, src.Parent),
		Parts: []sessiondata.Part{dataPart(said)},
	}, said
}

// indexName reads the name from the line of Codex's index that names a
// session.
func indexName(raw []byte) string {
	var e struct {
		Name string `json:"thread_name"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	return e.Name
}

// inputMark is in every line that holds what a person typed. A line of a
// megabyte that does not hold it is not parsed to learn so.
var inputMark = []byte(`"` + inputItem + `"`)

// isInput reports whether a line of a thread's file is the item the
// interface showed for what a person typed.
func isInput(line []byte) bool {
	if !bytes.Contains(line, inputMark) {
		return false
	}
	it, shown := shownIn(line)
	return shown && it.Type == inputItem
}

// shownIn reads the item a line holds, when the line is one the interface
// showed.
func shownIn(line []byte) (it shownItem, shown bool) {
	var env envelope
	var p payload
	if json.Unmarshal(line, &env) != nil || env.Type != "event_msg" ||
		json.Unmarshal(env.Payload, &p) != nil || p.Type != "item_completed" {
		return it, false
	}
	return it, json.Unmarshal(p.Item, &it) == nil
}

// titleRunes bounds a name taken from what a person typed. None of the 570
// names Codex gave was longer than 60 characters, and none held a line end.
const titleRunes = 60

// inputName names a session by the first thing a person typed, given the
// line that holds it. Codex shows a thread it gave no name by those words:
// in all 57 measured threads a person started, the title its own state kept
// was the text of this item with the space around it removed. A title is one
// line, so the name is the first line of that text, and no longer than a
// name Codex gives. An input that holds no text names nothing.
func inputName(line []byte) string {
	it, shown := shownIn(line)
	var items []contentItem
	if !shown || json.Unmarshal(it.Content, &items) != nil {
		return ""
	}
	var text strings.Builder
	for _, item := range items {
		if item.Type == "text" {
			text.WriteString(item.Text)
		}
	}
	name, _, _ := strings.Cut(strings.TrimSpace(text.String()), "\n")
	name = strings.TrimSpace(name)
	count := 0
	for at := range name {
		if count == titleRunes {
			return strings.TrimSpace(name[:at])
		}
		count++
	}
	return name
}

// convertHeader reads a thread's header: its first line, which holds the
// system prompt Codex sent, the tools a client added, and which thread
// started this one.
func convertHeader(rec *sessiondata.Record, src Source, p *payload, pl json.RawMessage) {
	rec.Flags = []string{"injected", sessiondata.FlagSystemPrompt}
	if sessiondata.HoldsValue(p.DynamicTools) {
		rec.Flags = append(rec.Flags, sessiondata.FlagToolSchemas)
	}
	// A thread taken from another holds that thread's header too. Only the
	// file's own header says who started the file's thread.
	if p.ID == src.Thread && p.ParentThread != "" {
		rec.StartedBy = streamOf(src.Session, p.ParentThread)
	}
	rec.Parts = []sessiondata.Part{dataPart(pl)}
}

// convertSettings reads the settings of one turn. A collaboration mode can add
// instructions for the model, in 2,456 of 6,838 measured.
func convertSettings(rec *sessiondata.Record, p *payload, pl json.RawMessage) {
	rec.Run = p.TurnID
	if developerInstructions(p.CollaborationMode) {
		rec.Flags = []string{sessiondata.FlagSystemPrompt}
	}
	rec.Parts = []sessiondata.Part{dataPart(pl)}
}

// convertUsage reads what the provider counted for one response. The model is
// on 23 of 14,456 measured; the turn's settings name it for the others.
func convertUsage(rec *sessiondata.Record, p *payload, pl json.RawMessage) {
	rec.Run = p.TurnID
	rec.Model = p.Model
	rec.Usage = usageOf(p.Usage)
	rec.Parts = []sessiondata.Part{dataPart(pl)}
}

// convertEvent reads what Codex reported about a turn: that it began, what a
// person sent it, that it ended, or that it was cut short. But for the
// person's words, each keeps the event as it came.
func convertEvent(rec *sessiondata.Record, src Source, p *payload, pl json.RawMessage, raw []byte) {
	switch p.Type {
	case "item_completed":
		if elsewhere(src, p) {
			copyOfOther(rec, raw)
			return
		}
		if !convertShown(rec, src, p, pl) {
			undescribed(rec, raw, laterEvents, "event", p.Type)
		}
		return
	case "task_started":
		// Nothing but the turn it began, which every one of these names.
		if startedElsewhere(src, p) {
			copyOfOther(rec, raw)
			return
		}
	case "task_complete":
		// Codex's own measure of the turn goes first, where a turn's
		// measurement is read. 5 of 6,672 measured hold none.
		if d, ok := durationPart(p.DurationMs); ok {
			rec.Flags = []string{"turn_duration"}
			rec.Parts = []sessiondata.Part{d}
		}
		// A turn an error ended is reported by this event too, with the
		// error beside the measure: 48 of 6,672 measured, for a provider
		// that was overloaded, a usage limit, and others. No turn_aborted
		// follows one. Left unmarked, it reads as a turn that finished.
		// The step's words are the error's message. With none, the step
		// showed that a turn failed and not why.
		if sessiondata.HoldsValue(p.Error) {
			rec.Flags = append(rec.Flags, "error")
			if said := errorMessage(p.Error); said != "" {
				rec.Parts = append(rec.Parts, textPart(sessiondata.PartText, said))
			}
		}
	case "turn_aborted":
		// A turn that ended any other way than the model finishing is
		// something the requester saw.
		rec.Flags = []string{"notice"}
	default:
		undescribed(rec, raw, laterEvents, "event", p.Type)
		return
	}
	rec.Run = p.TurnID
	rec.Parts = append(rec.Parts, dataPart(pl))
}

// errorMessage is what an error says in words: its message, when it holds
// one as text. An error of any other shape says nothing here, and the event
// kept beside it holds it whole.
func errorMessage(raw json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	return strings.TrimSpace(e.Message)
}

// durationPart is a turn's length in milliseconds under durationMs, the name
// a turn's measurement is read by. It reports false for anything but a
// number.
func durationPart(raw json.RawMessage) (sessiondata.Part, bool) {
	var ms json.Number
	if len(raw) == 0 || raw[0] == '"' || json.Unmarshal(raw, &ms) != nil || ms == "" {
		return sessiondata.Part{}, false
	}
	d, _ := json.Marshal(map[string]json.Number{"durationMs": ms})
	return dataPart(d), true
}

// shownItem is the part of an item the interface showed that the dialect
// reads.
type shownItem struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Content json.RawMessage `json:"content"`
	Kind    string          `json:"kind"`
	Thread  string          `json:"agent_thread_id"`
	Agent   string          `json:"agent_path"`

	// How something the agent said reached the person: "async" for what a
	// tool sent, and nothing for a message of the exchange.
	Delivery string `json:"delivery"`

	// What a call a script made was given, each under the name its type
	// of item uses, who asked for it, and how the call ended.
	Source    string          `json:"source"`
	Status    string          `json:"status"`
	Command   json.RawMessage `json:"command"`
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Changes   json.RawMessage `json:"changes"`
	Action    json.RawMessage `json:"action"`
	Path      json.RawMessage `json:"path"`

	// What it returned.
	Output string          `json:"aggregated_output"`
	Stdout string          `json:"stdout"`
	Result json.RawMessage `json:"result"`
}

// convertShown reads an item the interface showed, and reports whether it is
// one this dialect describes. Most are a second copy of an item of the
// exchange. Five say what no item of the exchange does: what a person typed,
// what a command a person ran did, what a tool said to the person, which call
// started which thread, and what a call a script made did.
func convertShown(rec *sessiondata.Record, src Source, p *payload, pl json.RawMessage) bool {
	var it shownItem
	if json.Unmarshal(p.Item, &it) != nil {
		return false
	}
	switch {
	case it.Type == inputItem && src.byPerson():
		convertInput(rec, p, &it)
	case it.Type == startItem && it.Kind == startKind && it.ID != "" && it.Thread != "":
		convertStart(rec, src, p, &it, pl)
	case it.Type == startItem && it.Kind == endKind && it.Thread != "":
		convertEnd(rec, src, p, &it, pl)
	case it.Type == commandItem && it.Source == sourcePerson:
		return convertCommand(rec, p, &it, pl)
	case it.Type == saidItem && it.Delivery == deliveryAsync && it.ID != "":
		convertSaid(rec, p, &it)
	case strings.HasPrefix(it.ID, nestedPrefix):
		return convertNested(rec, src, p, &it, pl)
	default:
		return false
	}
	return true
}

// convertInput reads what a person typed.
//
// Codex writes a person's words twice: in the message it sent the model, among
// text the runtime wrote itself, and in the item the interface showed, which
// holds the person's words and nothing else. The second is the step. In 57
// measured threads a person started, 1,461 of 1,470 turns hold one, and one
// of the other 9 says a retry started it. All 1,483 such items carry an id,
// given to no other item of their file and to no message.
//
// Only a thread a person started is read so. A thread Codex started, to work
// for another or to review one, holds the same item for what its parent or
// the runtime sent it: 3,255 of 4,738 measured are of those. They stay whole.
func convertInput(rec *sessiondata.Record, p *payload, it *shownItem) {
	rec.ID, rec.Run = it.ID, p.TurnID
	rec.From = sessiondata.FromExternal
	rec.Trigger = model.TriggerExternal
	rec.Flags = []string{"external_input"}
	rec.Parts = orWhole(pieces(it.Content, "input", inputPiece), p.Item, "the input holds no content")
}

// convertSaid reads what the agent said to the person through a tool.
//
// Two tools speak to the person while the agent works:
// send_message_to_user_async and request_user_input_async. Codex shows what
// they were given as something the agent said, and no message of the
// exchange holds it. Every other item of this type is a second copy of such
// a message, under that message's id: 60 of 60 measured on Codex 0.180.
// Read as a copy too, a message the person saw was only an argument of a
// tool call.
//
// The item is marked, and its id is the call's: 2 of 2 measured, one of
// each tool. The call and its result stay a tool step of their own. The
// first tool was not there for a script or for an agent a call started,
// tried once each.
func convertSaid(rec *sessiondata.Record, p *payload, it *shownItem) {
	rec.ID, rec.Run = it.ID, p.TurnID
	rec.From = sessiondata.FromAgent
	rec.Parts = orWhole(pieces(it.Content, "message", textPiece("Text", sessiondata.PartText)), p.Item, "the message holds no content")
}

// convertCommand reads a command a person ran, and reports whether it is one
// this dialect has measured.
//
// The item is written once, when the command has ended, and holds what ran
// and what it printed, as the item of a command a script ran does. It is not
// read as that one is. A tool step is something the agent asked for, and a
// count of an agent's tool calls must not hold what a person did by hand. So
// it is a command: something invoked in-line and not said to the model.
//
// The step's words are the command as Codex ran it, each word of the item's
// command in order, and then what it printed. The event is kept whole
// beside them: the exit code, the working directory and the time it took are
// in no other record. The message that tells the model what the person ran
// is in the user role, and stays whole as every such message does.
func convertCommand(rec *sessiondata.Record, p *payload, it *shownItem, pl json.RawMessage) bool {
	var words []string
	if json.Unmarshal(it.Command, &words) != nil || len(words) == 0 || it.ID == "" {
		return false
	}
	if _, read := ended(it.Status); !read {
		return false
	}
	rec.ID, rec.Run = it.ID, p.TurnID
	rec.Flags = []string{flagCommand}
	rec.Parts = []sessiondata.Part{textPart(sessiondata.PartText, strings.Join(words, " "))}
	if it.Output != "" {
		rec.Parts = append(rec.Parts, textPart(sessiondata.PartText, it.Output))
	}
	rec.Parts = append(rec.Parts, dataPart(pl))
	return true
}

// decided reports whether a message the model returned says what a review
// decided.
//
// Codex can review a step that needs permission by itself. It starts a
// thread for that, sends it the step in a turn, and the model there answers
// with an object that says whether the step may run. In the 558 threads of
// this kind among 642 measured files, 4,087 of 4,113 turns hold one such
// message, with one piece of text that is an object with an outcome: 4,078
// allow and 9 deny. The other 26 turns hold no answer at all.
//
// The message is the decision, and it is what the reviewer returned too, so
// it stays a record from the agent. The interface shows the same answer in
// an item of its own, with the same text in all 4,087 turns. That item is a
// second copy, as in any other thread, and stays whole: read as a step too,
// every review showed its answer twice.
//
// An outcome this dialect has not measured is not read as a decision, and
// neither is an answer that is no such object. It is then what an agent
// said, and nothing more.
func decided(content json.RawMessage) bool {
	var items []contentItem
	if json.Unmarshal(content, &items) != nil || len(items) != 1 || items[0].Type != answerOutput {
		return false
	}
	var answer struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal([]byte(items[0].Text), &answer) != nil {
		return false
	}
	return answer.Outcome == outcomeAllow || answer.Outcome == outcomeDeny
}

// convertStart reads the notice that a call started another thread.
//
// A model starts an agent of its own with a call, and Codex then writes this
// notice in the thread that made the call. It is the one record that names
// both ends: the thread that was started, and under the item's own id the
// call that asked for it. All 10 measured threads a call started are named by
// one, and each id is that of a spawn_agent call in the same file. A thread a
// call started writes the same notice when it starts one of its own.
//
// A thread Codex starts by itself to review a step is named by no record of
// the thread it came from: 0 of 580 measured. Only its own header names that
// thread, and nothing names a call.
func convertStart(rec *sessiondata.Record, src Source, p *payload, it *shownItem, pl json.RawMessage) {
	rec.Run = p.TurnID
	rec.Tool = it.ID
	rec.Child = streamOf(src.Session, it.Thread)
	rec.Parts = []sessiondata.Part{dataPart(pl)}
}

// convertEnd reads the notice that a thread a call started has ended.
//
// Codex writes it in the thread that started the other, when that one's turn
// is over. It names the thread, as the notice that it started does, so the
// record says which thread reports here with no inference. It is the runtime
// telling a thread that its child finished, and it opens no turn: it lies in
// the turn that was waiting.
//
// The step's words are the agent's path and the kind, the two things the
// item says in words. What the thread produced is not in it. That comes in a
// note of its own, the next item of the exchange, which names the agent by
// its path and names no thread.
//
// Measured on Codex 0.180, 6 threads a call started in 3 sessions: each is
// named by one such notice, written 1 to 6 milliseconds after the turn of
// the thread it names ended.
//
// The record's id is the item's own. Each of the 6 notices has one, given
// to no other item of its file and not to the notice that the thread
// started. Without it, a notice landed a second time after a crash was a
// second step, and the thread reported twice.
func convertEnd(rec *sessiondata.Record, src Source, p *payload, it *shownItem, pl json.RawMessage) {
	rec.ID, rec.Run = it.ID, p.TurnID
	rec.Trigger = model.TriggerNotification
	rec.Child = streamOf(src.Session, it.Thread)
	if it.Agent != "" {
		rec.Parts = append(rec.Parts, textPart(sessiondata.PartText, it.Agent))
	}
	rec.Parts = append(rec.Parts, textPart(sessiondata.PartText, it.Kind), dataPart(pl))
}

// convertNested reads a call a script made, and reports whether it is one
// this dialect has measured.
//
// A model that works through the exec tool asks for one call, and the script
// in it runs commands, calls MCP servers, changes files and searches. The
// exchange holds the script and what it printed. Only the item the interface
// showed holds each call the script made: 10,079 measured, beside 7,354 exec
// calls. The item is written once, when the call has ended, so it is the
// call and its result at once: one record with both parts, under the item's
// own id. No id was given to two such items of one session.
//
// Nothing names the exec call a nested call ran under. Its place among the
// lines does not say it either: 895 of the 10,079 were written while no call
// of the exchange waited for its output, for a command that outlived the
// script that started it. So the step belongs to its turn and to nothing
// closer.
//
// The call is named by the item's type, the only name Codex records for it,
// but for a call to an MCP server, which states its server and its tool.
//
// The result keeps the event whole beside its text. The exit code, the
// working directory and the times Codex measured are in no other record.
func convertNested(rec *sessiondata.Record, src Source, p *payload, it *shownItem, pl json.RawMessage) bool {
	call := sessiondata.Part{Kind: sessiondata.PartCall, ID: it.ID, Name: it.Type, State: model.ContentAvailable}
	var output string
	switch it.Type {
	case commandItem:
		call.Data, output = it.Command, it.Output
	case "McpToolCall":
		call.Name, call.Data, output = it.Tool, it.Arguments, mcpText(it.Result)
		if it.Server != "" {
			call.Server, call.ServerTool = it.Server, it.Tool
		}
	case changeItem:
		call.Data, output = it.Changes, it.Stdout
	case "WebSearch":
		call.Data = it.Action
	case "Extension":
		// Codex 0.149 and later show a search so. The item's kind is the
		// only name it has. Another kind has not been measured as a nested
		// call.
		if it.Kind != searchKind {
			return false
		}
		call.Name, call.Data = it.Kind, it.Action
	case "ImageView":
		call.Data = it.Path
	default:
		return false
	}
	failed, read := ended(it.Status)
	declined := it.Type == commandItem && it.Status == statusDeclined
	if declined {
		// A person was asked whether the command may run, and said no. It
		// did not run, so the item holds no output and no exit code. The
		// step still says what the agent asked for, and it is read as
		// failed: with no word on how it ended, a reader would take a
		// command that never ran for one that printed nothing. The event
		// kept beside the result says declined. Measured once, in 13
		// threads of Codex 0.180, and only for a command.
		refused := true
		failed, read = &refused, true
	}
	if !read || call.Name == "" || len(call.Data) == 0 {
		return false
	}
	call.Bytes = len(call.Data)
	result := sessiondata.Part{Kind: sessiondata.PartResult, Of: it.ID, Failed: failed,
		Text: output, Data: pl, State: model.ContentAvailable, Bytes: len(output)}
	if output == "" {
		result.Bytes = len(pl)
	}
	rec.ID, rec.Run = it.ID, p.TurnID
	rec.Parts = []sessiondata.Part{call, result}
	if declined {
		// The item is the call and the decision on it at once, so the
		// record is a decision too, and its one piece of text is the word
		// Codex wrote for what was decided. A review's answer is read the
		// same way in its own thread. Here the record names the call
		// itself, so the two are joined with no inference.
		rec.Flags = []string{flagPermission}
		rec.Parts = append(rec.Parts, textPart(sessiondata.PartText, it.Status))
	}
	// The files a patch changed, when it ran: a patch that failed changed
	// none, and none was measured.
	if it.Type == changeItem && it.Status == statusCompleted {
		if changed, ok := nativeChanges(src, it, rec.Time); ok {
			rec.Parts = append(rec.Parts, changed)
		}
	}
	return true
}

// ended reads the word an item gives for how its call ended. An item that
// gives none says neither: a search and an image looked at give none, in all
// 381 measured. A word this dialect has not measured is not read, and its
// item stays whole. A command a person declined is the one other word
// measured, and convertNested reads it, for a command alone.
func ended(status string) (failed *bool, read bool) {
	switch status {
	case "":
		return nil, true
	case statusCompleted, statusFailed:
		f := status == statusFailed
		return &f, true
	}
	return nil, false
}

// mcpText is the text an MCP server returned to a nested call: the text
// pieces of the result's content, in order. All 247 measured results hold
// one, and 2 hold an image beside it, which stays in the event the result
// keeps whole.
func mcpText(result json.RawMessage) string {
	var r struct {
		Content []contentItem `json:"content"`
	}
	if json.Unmarshal(result, &r) != nil {
		return ""
	}
	var texts []string
	for _, c := range r.Content {
		if c.Type == "text" && c.Text != "" {
			texts = append(texts, c.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// inputPiece reads one piece of what a person sent: text, or an image.
func inputPiece(it contentItem) (sessiondata.Part, bool) {
	switch it.Type {
	case "text":
		return textPart(sessiondata.PartText, it.Text), true
	case "image":
		return imagePart(it.ImageURL)
	}
	return sessiondata.Part{}, false
}

// imagePart is an image a person pasted. Codex records it as a data URL, its
// type and its bytes in base64: all 5 measured are. An image given by its
// path on the person's disk, 182 measured, is not one: the file is not read,
// and the piece is kept as it came.
func imagePart(url string) (sessiondata.Part, bool) {
	rest, isData := strings.CutPrefix(url, "data:")
	media, data, isBase64 := strings.Cut(rest, ";base64,")
	if !isData || !isBase64 || media == "" || data == "" {
		return sessiondata.Part{}, false
	}
	d, _ := json.Marshal(data)
	return sessiondata.Part{Kind: sessiondata.PartMedia, Media: media, Data: d,
		State: model.ContentAvailable, Bytes: len(data)}, true
}

// convertItem reads one item of the exchange with the model.
func convertItem(rec *sessiondata.Record, src Source, p *payload, raw []byte) {
	switch p.Type {
	case "message":
		if p.Role != "assistant" {
			later(rec, raw, "a message in the "+p.Role+" role")
			return
		}
		parts := pieces(p.Content, "content", textPiece(answerOutput, sessiondata.PartText))
		setItem(rec, p, sessiondata.FromAgent, orWhole(parts, raw, "the message holds no content"))
		if src.Origin == originReview && decided(p.Content) {
			rec.Flags = []string{flagPermission}
		}
	case "reasoning":
		setItem(rec, p, sessiondata.FromAgent, reasoningParts(p))
	case "function_call":
		setItem(rec, p, sessiondata.FromAgent, []sessiondata.Part{callPart(p, functionInput(p.Arguments))})
	case "custom_tool_call":
		setItem(rec, p, sessiondata.FromAgent, []sessiondata.Part{callPart(p, p.Input)})
	case "function_call_output", "custom_tool_call_output":
		if p.CallID == "" {
			// Content a client put into the exchange in the shape of a
			// result. It answers no call: 16 of 12,270 measured.
			later(rec, raw, "a result that names no call")
			return
		}
		setItem(rec, p, sessiondata.FromExternal, []sessiondata.Part{resultPart(p)})
		if launchAck(p.Output) {
			rec.Flags = []string{"launch_ack"}
		}
	case noteItem:
		parts, dropped := noteParts(p.Content)
		if len(parts) == 0 {
			// Nothing a reader can read. The line is kept as it is.
			later(rec, raw, "a note between agents with no text")
			return
		}
		setItem(rec, p, sessiondata.FromRuntime, parts)
		rec.Dropped = append(rec.Dropped, dropped...)
		thread := src.Started[p.Author]
		if thread != "" && strings.HasPrefix(parts[0].Text, noteAnswer) {
			// What a thread this one started produced. The note names its
			// author by path, and the notices of that thread in this file
			// hold the same path beside the thread's id, so the record says
			// which stream reports here. All 8 measured answers name a
			// thread so. Codex gives no path twice: a second start under a
			// taken name was refused, measured once, after the first agent
			// had ended.
			rec.Trigger = model.TriggerNotification
			rec.Child = streamOf(src.Session, thread)
			return
		}
		// A task from the thread that started this one, a message an agent
		// sent while it worked, or a note whose author no notice of this
		// file names. It was put into this thread's context. A message sent
		// at work is not what the agent produced: joined as that, an agent
		// reported before it was done, and once more when it was.
		rec.Flags = []string{flagInjected}
	default:
		undescribed(rec, raw, laterItems, "item", p.Type)
	}
}

// noteParts reads a note one agent sent another.
//
// Codex carries a task to the thread it starts, and that thread's answer
// back, as an item of the exchange with an author and a recipient. Neither
// model wrote it in this form: the runtime put it into the context of the
// thread that receives it. So it is a step of the thread it was put into:
// the runtime reporting what a started thread produced, when the note is the
// answer of a thread this one started, and material injected into a context
// otherwise.
//
// Its text says what kind of note it is, who sent it and what it carries.
// A piece can be content only the provider can read, as a thought is. Those
// bytes are not landed and their size is. Measured on Codex 0.180, 6 threads
// a call started: each got one task, text followed by such a piece of 184 or
// 204 bytes, and sent one answer back, text alone. The piece is the message
// argument of the call that started the thread, byte for byte, so the task
// cannot be read in either thread. What an agent sent while it worked, 2
// measured, holds such a piece too: its text says who sent it and not what.
func noteParts(content json.RawMessage) (parts []sessiondata.Part, dropped []sessiondata.Drop) {
	var items []json.RawMessage
	if len(content) == 0 || json.Unmarshal(content, &items) != nil {
		return nil, nil
	}
	for _, raw := range items {
		var piece struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Encrypted string `json:"encrypted_content"`
		}
		switch {
		case json.Unmarshal(raw, &piece) != nil:
			parts = append(parts, rawPart(raw, "the content is not text"))
		case piece.Type == noteText && piece.Text != "":
			parts = append(parts, textPart(sessiondata.PartText, piece.Text))
		case piece.Type == noteEncrypted && piece.Encrypted != "":
			dropped = append(dropped, sessiondata.Drop{What: "encrypted content",
				Bytes: len(piece.Encrypted), Why: sessiondata.WhyProviderEncrypted})
		default:
			parts = append(parts, rawPart(raw, "the content is not text"))
		}
	}
	// A note of pieces this dialect does not read holds no text, and is
	// not described.
	for _, p := range parts {
		if p.Kind == sessiondata.PartText {
			return parts, dropped
		}
	}
	return nil, nil
}

// setItem fills a record with an item this dialect describes: who it came
// from, its parts, the id and the turn every item carries, and what of it no
// reader can use.
func setItem(rec *sessiondata.Record, p *payload, from sessiondata.From, parts []sessiondata.Part) {
	rec.From, rec.Parts = from, parts
	rec.ID = p.ID
	rec.Run = p.Passthrough.TurnID
	rec.Dropped = encrypted(p)
}

// encrypted is the dropped entry for content the provider returned in a form
// only it can read. The bytes are not landed, and their size is: 16,193
// reasoning items, 318 compactions and 79 messages measured hold some.
func encrypted(p *payload) []sessiondata.Drop {
	var s string
	if json.Unmarshal(p.EncryptedContent, &s) != nil || s == "" {
		return nil
	}
	what := "encrypted content"
	if p.Type == "reasoning" {
		what = "encrypted reasoning"
	}
	return []sessiondata.Drop{{What: what, Bytes: len(s), Why: sessiondata.WhyProviderEncrypted}}
}

// contentItem is one piece of a message, a reasoning summary, a result or a
// person's input.
type contentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
}

// pieces reads a list of pieces as parts. Codex records a message's content,
// a reasoning summary and a person's input so: a list, each piece with a type.
// read turns a piece into a part, and reports false for one it does not
// read. Such a piece keeps its bytes, and so does a value that is no list.
func pieces(list json.RawMessage, what string, read func(contentItem) (sessiondata.Part, bool)) []sessiondata.Part {
	if len(list) == 0 {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(list, &items) != nil {
		return []sessiondata.Part{rawPart(list, "the "+what+" is not a list")}
	}
	parts := make([]sessiondata.Part, 0, len(items))
	for _, raw := range items {
		var it contentItem
		if json.Unmarshal(raw, &it) == nil {
			if part, ok := read(it); ok {
				parts = append(parts, part)
				continue
			}
		}
		parts = append(parts, rawPart(raw, "the "+what+" is not text"))
	}
	return parts
}

// orWhole is the parts read, or the bytes they were read from when there are
// none. A record with no part keeps nothing of its line. No measured message
// and no measured input is empty, of 9,317 and 5,651.
func orWhole(parts []sessiondata.Part, raw []byte, why string) []sessiondata.Part {
	if len(parts) > 0 {
		return parts
	}
	return []sessiondata.Part{rawPart(raw, why)}
}

// textPiece reads the pieces of one type as text of one kind.
func textPiece(typ string, kind sessiondata.PartKind) func(contentItem) (sessiondata.Part, bool) {
	return func(it contentItem) (sessiondata.Part, bool) {
		return textPart(kind, it.Text), it.Type == typ
	}
}

func textPart(kind sessiondata.PartKind, text string) sessiondata.Part {
	return sessiondata.Part{Kind: kind, Text: text, State: model.ContentAvailable, Bytes: len(text)}
}

// reasoningParts is what Codex kept of a thought. The provider returns the
// thought encrypted, and beside it a summary in plain words for some: 2,157
// of 16,193 measured. The summary is the only reasoning a reader can have,
// and a thought with none is unavailable.
func reasoningParts(p *payload) []sessiondata.Part {
	parts := pieces(p.Summary, "reasoning summary", textPiece("summary_text", sessiondata.PartReasoning))
	if len(parts) == 0 {
		parts = []sessiondata.Part{{Kind: sessiondata.PartReasoning, State: model.ContentUnavailable}}
	}
	// No measured record holds the thought itself in plain words. One that
	// does keeps it as it came.
	if sessiondata.HoldsValue(p.Content) {
		parts = append(parts, rawPart(p.Content, "the reasoning content is not one this dialect describes"))
	}
	return parts
}

// callPart is a tool call with the input given.
func callPart(p *payload, input json.RawMessage) sessiondata.Part {
	part := sessiondata.Part{Kind: sessiondata.PartCall, ID: p.CallID, Name: p.Name,
		Data: input, State: model.ContentAvailable, Bytes: len(input)}
	if server, ok := strings.CutPrefix(p.Namespace, mcpNamespace); ok && server != "" {
		part.Server, part.ServerTool = server, p.Name
	}
	return part
}

// functionInput is a function's arguments. The provider returns them as JSON
// inside a string, and the JSON is what a reader wants. Anything else stays
// as it came.
//
// Arguments that hold a byte that is not valid UTF-8 stay as they came too.
// The decoder puts U+FFFD in the place of such a byte and says nothing, so
// the JSON read out of the string was no longer what the source held, and
// no record said so. Left as they came, the writer takes them out and says
// why, as it does for any data that holds such a byte.
func functionInput(raw json.RawMessage) json.RawMessage {
	var s string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &s) != nil || !json.Valid([]byte(s)) {
		return raw
	}
	return json.RawMessage(s)
}

// resultPart is what a tool returned. Codex records it as one string, or as a
// list of pieces. The text of a list is its text pieces joined. A list that
// holds anything but text, such as an image, travels whole beside the text:
// the source it came from can be removed, and this would be the only copy.
//
// Codex writes how a script ended at the head of its output, see scriptEnded.
// The output of any other tool does not say whether the call failed.
func resultPart(p *payload) sessiondata.Part {
	part := sessiondata.Part{Kind: sessiondata.PartResult, Of: p.CallID, State: model.ContentAvailable}
	out := p.Output
	if len(out) == 0 || string(out) == "null" {
		return part
	}
	var text string
	if json.Unmarshal(out, &text) == nil {
		part.Text, part.Bytes = text, len(text)
		part.Failed = scriptEnded(text)
		return part
	}
	var items []contentItem
	textOnly := json.Unmarshal(out, &items) == nil
	if textOnly && len(items) > 0 && items[0].Type == "input_text" {
		part.Failed = scriptEnded(items[0].Text)
	}
	var texts []string
	for _, it := range items {
		if it.Type != "input_text" {
			textOnly = false
			continue
		}
		texts = append(texts, it.Text)
	}
	part.Text = strings.Join(texts, "\n")
	part.Bytes = len(part.Text)
	if !textOnly || len(texts) == 0 {
		part.Data, part.Bytes = out, len(out)
	}
	return part
}

// scriptEnded reads how a script ended from the head of its output, and is
// nil when the head does not say.
//
// The exec tool runs a script, and wait returns what a script still running
// did since. Codex puts a head before what the script printed: how it ended
// on one line, and the time it took on the next (code_mode/mod.rs and
// output.rs, openai/codex ad64a55). It is the first piece of a list, or the
// start of the one string. A script that threw has failed. One that still
// runs or was terminated did neither. Measured on Codex 0.180: 34 scripts
// completed, 3 failed, one of them under wait, and 2 were still running.
//
// A result does not name its tool, so the head is told by both its lines.
// What a script printed comes after the head and is never read for it.
//
// A script that completed says nothing of the commands it ran. Each of those
// is a step of its own, with an ending of its own.
func scriptEnded(head string) *bool {
	how, rest, _ := strings.Cut(head, "\n")
	if !strings.HasPrefix(rest, "Wall time ") {
		return nil
	}
	switch how {
	case "Script completed", "Script failed":
		failed := how == "Script failed"
		return &failed
	}
	return nil
}

// launchAck reports whether a result says only that a thread was started.
//
// The call that starts a thread returns the name of the task, and beside it
// the nickname Codex gave the agent unless the configuration hides it
// (multi_agents_v2/spawn.rs, openai/codex 254fb63). The nickname is null for
// an agent that has none. What the thread produced comes later, in the
// thread's own file. Read as that output, the result would give every such
// call an answer it never had.
//
// It is told by its shape. A result names its call by id and not by name, so
// nothing on the record says which tool it answers. A result with any other
// key is not taken for one. Of 2,081 measured results of a function, 10 have
// the shape, and all 10 answer spawn_agent. They hold the name alone, written
// by Codex 0.153 to 0.162. The form with the nickname is read in the source
// and not measured.
//
// An earlier set of tools returns the thread's id under agent_id
// (multi_agents/spawn.rs). No measured result has it, so it is not read.
func launchAck(output json.RawMessage) bool {
	var text string
	var ack map[string]json.RawMessage
	if json.Unmarshal(output, &text) != nil || json.Unmarshal([]byte(text), &ack) != nil {
		return false
	}
	if _, named := ack["task_name"]; !named {
		return false
	}
	for key := range ack {
		if key != "task_name" && key != "nickname" {
			return false
		}
	}
	return true
}

// usage is what a usage record counts for one response.
type usage struct {
	Input      int `json:"input_tokens"`
	Cached     int `json:"cached_input_tokens"`
	CacheWrite int `json:"cache_write_input_tokens"`
	Output     int `json:"output_tokens"`
}

// usageOf reads a response's token counts.
//
// Codex counts inside the input both the tokens read from the cache and the
// tokens written to it. The format counts the three apart, so the input here
// is what was neither read from the cache nor written to it. Taking out the
// read tokens alone left the written ones in the input and counted them once
// more as written: an input of 1,000 with 400 read and 500 written landed as
// 1,500.
//
// Codex's own count of what was not read is TokenUsage::non_cached_input
// (protocol.rs, openai/codex 16dc7ef). That the written tokens lie in the
// input too is read in a test of Codex, parses_cache_write_token_usage
// (codex-api/src/sse/responses.rs, openai/codex ad64a55): an input of 100,
// 40 read and 60 written, with a total of 110 beside an output of 10.
//
// The cached count was never above the input, and the cache write count was
// 0, in all 14,456 measured here, and in 76 responses of Codex 0.180. So no
// response with written tokens was measured on this machine. A reviewer
// measured 678 on Codex 0.177: in each, the read and the written tokens
// together are not above the input.
func usageOf(raw json.RawMessage) *sessiondata.Usage {
	var u usage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &u) != nil {
		return nil
	}
	read, written := max(u.Cached, 0), max(u.CacheWrite, 0)
	return &sessiondata.Usage{
		Input:  max(u.Input-read-written, 0),
		Output: u.Output, CacheRead: read, CacheWrite: written,
	}
}

// developerInstructions reports whether a turn's collaboration mode holds
// instructions for the model.
func developerInstructions(raw json.RawMessage) bool {
	var mode struct {
		Settings struct {
			DeveloperInstructions json.RawMessage `json:"developer_instructions"`
		} `json:"settings"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	if json.Unmarshal(raw, &mode) != nil {
		// A shape this dialect cannot read could hold them.
		return true
	}
	return sessiondata.HoldsValue(mode.Settings.DeveloperInstructions)
}

// withheld is every flag a reader may withhold. A record this dialect does
// not read could carry the system prompt or the tools' schemas, and a reader
// withholding them is better kept from it than shown it.
func withheld() []string {
	return []string{sessiondata.FlagSystemPrompt, sessiondata.FlagToolSchemas}
}

// undescribed keeps a record whose type this dialect does not describe. A
// type it has measured waits for a later version. One it has never met is a
// notice too, so a type a new Codex writes is seen.
func undescribed(rec *sessiondata.Record, raw []byte, measured map[string]bool, kind, name string) {
	what := kind + " \"" + name + "\""
	if measured[name] {
		later(rec, raw, what)
		return
	}
	unknown(rec, raw, what+" is not one this dialect describes")
}

// later keeps a record this dialect has measured and does not describe yet,
// whole, so a later version can read it without the source.
func later(rec *sessiondata.Record, raw []byte, what string) {
	rec.Flags = withheld()
	rec.Parts = []sessiondata.Part{rawPart(raw, what+" is not described yet")}
}

// copyOf keeps a line Codex copied from the thread that started this one,
// whole, and reads nothing from it. The line is a step of the thread it was
// copied from, and that thread's own file holds it. Read here it became a
// step of this thread too: a copied header was a second system prompt, and
// the copied end of the starting thread's turn was a turn this thread never
// ran, ended as aborted. Both were in each of the 6 measured threads.
//
// The line names no item, so it can not take the place of the line it is a
// copy of, whichever of the two lands first. It can hold the system prompt
// and the tools, and is named for what a reader may withhold.
func copyOf(rec *sessiondata.Record, raw []byte) {
	rec.Flags = withheld()
	rec.Parts = []sessiondata.Part{rawPart(raw, "a copy of a record of the thread that started this one")}
}

// elsewhere reports whether an event the interface showed happened in
// another thread than the one whose file holds it.
//
// A person can ask Codex to review a change, and Codex then starts a thread
// for the review. While the review runs, Codex writes what the review's
// thread shows into the file of the thread that asked as well: the same
// item, under the same id, naming the review's thread and its turn. Read as
// the asking thread's own, each was a step of the wrong thread, and it took
// the id from the step of the thread that did the work.
//
// Measured on Codex 0.180, 2 sessions a person asked a review in: the
// thread that asked holds 6 such events, what each review was sent and 4
// commands, and each names the review's thread, whose own file holds an
// item of the same id. All 119 such events in the 20 files of 10 other
// sessions name the thread of their own file.
//
// An event that names no thread is read as the file's own.
func elsewhere(src Source, p *payload) bool {
	return p.ThreadID != "" && p.ThreadID != src.Thread
}

// startedElsewhere reports whether a turn's start is the start of a turn of
// another thread.
//
// Codex writes the start of a review's turn into the file of the thread
// that asked too, as it writes what the review shows, see elsewhere. That
// event names no thread. It does name the turn it runs under, and a turn of
// a thread a person started runs under no other. Read as the asking
// thread's own, it opened a turn there that held nothing.
//
// Measured on Codex 0.180: all 21 starts of a turn in 10 threads a person
// started, with no review asked, name themselves as the turn they run
// under. The 2 starts of a review's turn written into the 2 threads that
// asked name the asking thread's turn. Only a thread no thread started is
// read so: a turn of a thread another thread started names another turn in
// the thread's own file, in all 11 turns of 10 such threads.
func startedElsewhere(src Source, p *payload) bool {
	return src.Parent == "" && p.RootTurnID != "" && p.RootTurnID != p.TurnID
}

// copyOfOther keeps such an event whole. It gives no id, turn or call, as a
// copy of the starting thread's history gives none, see copyOf.
func copyOfOther(rec *sessiondata.Record, raw []byte) {
	rec.Flags = withheld()
	rec.Parts = []sessiondata.Part{rawPart(raw, "a copy of a record of another thread of the session")}
}

// unknown keeps a record this dialect has never measured, whole, and says the
// runtime reported something.
func unknown(rec *sessiondata.Record, raw []byte, why string) {
	rec.Flags = append([]string{"notice"}, withheld()...)
	rec.Parts = []sessiondata.Part{rawPart(raw, why)}
}

func dataPart(raw json.RawMessage) sessiondata.Part {
	return sessiondata.Part{Kind: sessiondata.PartData, Data: raw, State: model.ContentAvailable, Bytes: len(raw)}
}

// rawPart keeps bytes the dialect could not describe, every one of them.
func rawPart(b []byte, why string) sessiondata.Part {
	p := sessiondata.Part{Kind: sessiondata.PartUnknown, Text: why, State: model.ContentAvailable, Bytes: len(b)}
	p.SetRaw(b)
	return p
}
