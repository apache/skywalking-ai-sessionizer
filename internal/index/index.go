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

// Package index holds the derived lookup structure the assembler resolves
// conversation structure against.
//
// The index exists because structure resolution needs identifiers, not content:
// removing duplicate records needs record ids, provider-call grouping needs message ids,
// tool joins need tool-use ids, spawn joins need agent and run ids. None of it
// reads message text. The index is much smaller than the landed payload it
// describes, which is what lets the whole thing stay resident with random
// access. docs/en/concepts-and-designs/conversation-assembly.md gives the
// measured ratio, and docs/en/formats/storage-root.md the size on a later
// sample.
//
// It is DERIVED and DISPOSABLE. Deleting it loses nothing; it rebuilds from the
// landed files. Nothing downstream may treat it as authoritative.
package index

// Schema is the on-disk index version. Bump it when Entry, Block or Body
// changes; a mismatch discards the index and rebuilds rather than migrating.
const Schema = 18

// Kind classifies a record without reading it.
type Kind uint8

const (
	KindUnknown Kind = iota
	KindUser
	KindAssistant
	KindAttachment
	KindSystem
	KindMeta     // agent sidecar
	KindJournal  // workflow journal record
	KindManifest // workflow manifest
	KindScript   // workflow script
	KindOther    // an out-of-band record type carrying no uuid
	KindChanges  // a workspace change record; evidence, never a step
	// KindProviderBody is a body the runtime exchanged with its model
	// provider; evidence, never a step, and in no derived lookup.
	KindProviderBody
	// KindExecution is what an observer saw a tool call do; evidence, never
	// a step.
	KindExecution
)

// Trigger says what caused a prompt cycle.
//
// A role, not a runtime field: an adapter maps whatever its runtime calls this
// onto one of these. The distinction decides where a Talk begins -
// external input starts a Talk, a runtime notification continues one.
type Trigger uint8

const (
	TriggerNone Trigger = iota
	TriggerExternal
	TriggerNotification
	TriggerOther
)

// Flags carry small facts that a lookup needs but that no identifier expresses.
//
// They are bits rather than fields because each is a yes/no an adapter can
// answer from a single source field, and the alternative - storing the runtime
// value - would put that runtime's vocabulary in the index.
//
// It is 32 bits wide. It was 16 until the sixteenth flag was taken, and a
// seventeenth then had no bit. The wider type costs two bytes an entry.
type Flags uint32

const (
	// FlagSynthetic marks an assistant-role record fabricated by the client
	// rather than returned by a provider. It must never be counted as output.
	FlagSynthetic Flags = 1 << iota
	// FlagEpochBoundary marks an explicit model-context reset. This is the ONLY
	// admissible evidence of one; it is never inferred from token counters.
	FlagEpochBoundary
	// FlagEpochSummary marks the carried-forward summary that reset produced.
	FlagEpochSummary
	// FlagStopReason marks a fragment carrying a provider stop reason, which says
	// the call finished and its usage numbers are real.
	//
	// It does NOT identify the last fragment. A main transcript stamps the same
	// stop reason on every fragment of a call, so only line order finds the last
	// one. A call with no stop reason anywhere still has a usage block, but its
	// output count is a streaming stub of a few tokens - so usage availability is
	// gated on this flag, never on the field being present.
	FlagStopReason
	// FlagExternalInput marks a record carrying input that originated outside
	// the agent. Some of these exist ONLY as attachments, with no message twin,
	// so a reader following messages alone loses real human input.
	FlagExternalInput
	// FlagInjection marks material the harness injected into model context. It
	// shapes a response as much as an external turn does, and in some runtimes
	// it is the only record of an input.
	FlagInjection
	// FlagChildResult marks a synchronous child return: a result that repeats
	// the child's own output. The child stream owns that output, so a renderer
	// drops this copy rather than showing the same work twice.
	FlagChildResult
	// FlagError marks a provider or runtime error record.
	FlagError
	// FlagInterrupt marks an externally initiated interruption.
	FlagInterrupt
	// FlagTurnDuration marks a runtime-reported duration for a completed turn.
	FlagTurnDuration
	// FlagCommand marks a command invoked in-line rather than said to the model.
	FlagCommand
	// FlagNotice marks the runtime telling the requester about the session
	// itself - a transport dropped, a fallback taken, a summary of time away.
	FlagNotice
	// FlagLaunchAck marks an acknowledgement that a child agent started. It is
	// NOT a result, and treating it as one attributes an empty output to every
	// asynchronous delegation.
	FlagLaunchAck
	// FlagAuxiliary marks a record whose child stream is a plain model call
	// the agent made inside its own work, not a child agent. The stream is
	// kept apart so the continuity check does not run across it, and the
	// call that opened it stays a tool step. Set by the adapter from what it
	// saw directly under the tool; never inferred here.
	FlagAuxiliary
	// FlagInternalCall marks a model call the framework made for its own
	// purpose, which takes no part in the history of its stream, and
	// FlagTurnCall one that does. Set by the adapter from what the call's start
	// said. A runtime whose every call is a turn sets neither, as Claude Code
	// does; a call of a runtime that sets them and carries neither has an
	// unknown class, and is never compared.
	FlagInternalCall
	FlagTurnCall
	// FlagPermission marks a decision on whether a step may run: allowed or
	// refused, by a reviewer or a person the runtime asked or by the runtime
	// itself. It
	// is a fact about the session and not something said to the requester,
	// so it becomes a control step and never a message, also where the
	// record is the response of a model that reviewed the step. Set by the
	// adapter from a record that says what was decided; never inferred here.
	FlagPermission
)

// Has reports whether every bit in f is set.
func (v Flags) Has(f Flags) bool { return v&f == f }

// Entry is one indexed record.
//
// Every field is fixed width with no pointers or strings - identifiers are
// interned to uint32 - so the entry array is one contiguous allocation and the
// persisted form is a flat block.
type Entry struct {
	// Landed location: which landed file, and which line within it. This is the
	// only position the index needs - resolution never reads source positions,
	// and ordering by (Seq, Row) already reproduces source order because landed
	// sequences are monotonic and deltas are contiguous.
	//
	// Source position and integrity live in the landed record's own envelope,
	// beside the bytes they describe. Duplicating them here would cost 12 of
	// 69 bytes per entry for data one dereference away that nothing reads.
	Seq uint32
	Row uint32

	Stream uint32 // interned: "main" or an agent id
	// Batch groups records the runtime filed together under one orchestration -
	// a set of child agents started as a unit. It is a join key for resolving
	// which call started which child, and nothing in the model corresponds to
	// it.
	Batch uint32
	Kind  Kind
	TS    int64 // record timestamp, unix nanoseconds; 0 when absent

	Trigger Trigger
	Flags   Flags

	// Interned join keys, named for the ROLE they play rather than for any one
	// runtime's field. An adapter maps its own identifiers onto these; nothing
	// here may carry a runtime's vocabulary, because a rename in that runtime
	// must not reach past its adapter.
	//
	// 0 means absent, which is common: many record types carry no identity.
	Record uint32 // this record's own id
	Parent uint32 // its containment parent
	Call   uint32 // the provider call this record is a fragment of
	// Run is one loop the agent performed in response to a trigger.
	//
	// The runtime supplies the grouping; the assembler builds a Run node per
	// distinct value. It is not one model call - a run averages thirteen of
	// them - and the agent does not start its own: every run measured was
	// triggered from outside the loop, by input or by the runtime reporting
	// that a child had finished.
	Run uint32

	// Continues is the record a new model context resumes from, across a reset.
	// Present only on a reset boundary, where it is the only link back: the
	// boundary's own parent is empty.
	Continues uint32
	// Tool is the tool use this record is about, where the runtime says so
	// outside the content blocks - a child's sidecar naming the call that
	// created it, or a notification naming the call it completes.
	Tool uint32
	// Child is the child agent stream this record names, whether it is
	// announcing that one started or that one finished. It is what makes the
	// join to a child possible from the parent's side.
	Child uint32
	// StartedBy is the stream that started this record's own stream, for a child
	// of a child. Without it a nested child attaches to the parent lineage
	// rather than to the agent that started it.
	StartedBy uint32
	// Label is a name the runtime gave something - a conversation's title, what
	// a child agent was asked to do, a workflow's name. It is the only naming
	// evidence in the data; everything else has to be derived.
	Label uint32

	// Ord is the record's own position in its stream, as its source numbered
	// the line. It is the one source position the index keeps, and it is kept
	// because a join needs to know whether a stream's records are all there: a
	// missing line leaves no other trace, since landed rows are dense. It keeps
	// the source's own width: a number narrowed to fit would make a partial
	// stream look whole.
	Ord uint64

	// Blocks indexes into Index.Blocks: [BlockFirst, BlockFirst+BlockCount).
	BlockFirst uint32
	BlockCount uint32
}

// BodyRole is which side of a provider call a body is.
type BodyRole uint8

const (
	BodyRoleUnknown BodyRole = iota
	BodyRoleRequest
	BodyRoleResponse
)

// Body is what a provider-body record's manifest carries that joins it to a
// call, for the records of kind KindProviderBody.
//
// It is a table of its own, as Blocks is, because only a small share of records
// are bodies and every record would otherwise pay for these fields. The values
// are in the manifest, which is the record's last part, so they are read while
// landing: the assembler joins a body to its call from the index alone and
// never opens a landed file.
type Body struct {
	Entry uint32 // index into Index.Entries
	Role  BodyRole
	// Request is the provider's own id for the request a RESPONSE answers. A
	// request body has none: the runtime names the request file before the
	// provider has answered, so the id does not exist yet.
	Request uint32
	// Previous is the request id of the call before this one, which a REQUEST
	// carries. It is the link a request that names no call has to the
	// conversation it continues, and it names a response's Request. A request
	// whose runtime knew its call carries that on its entry's Call, as a
	// response does, and joins by it.
	Previous uint32

	// What the manifest says about the call's history (pkg/providerbody,
	// history.go), so the assembler compares calls from the index alone. Form
	// is the interned name of the rules the fields were written under; zero
	// for a body landed before asz wrote them, which is never compared.
	Form uint32
	// Thread is the provider thread a request starts or continues, and
	// ThreadPrevious the interned message id a continue request names.
	Thread         ThreadKind
	ThreadPrevious uint32
	// System is the interned digest of a request's system prompt without its
	// bookkeeping; zero when the request carries nothing else. SystemUnknown
	// says the manifest named one that is not a digest, so the prompt is not
	// known, which is not the same as there being none.
	System        uint32
	SystemUnknown bool
	// List says how a request's message list is written. Its entries are
	// Messages[MsgFirst:MsgFirst+MsgCount]: the whole list, or what follows
	// the first ListKeep entries of the list of the record ListBase names.
	// ListWhy and ListCount say why a list is unavailable, interned, and how
	// many messages a list too large held.
	List               ListKind
	ListBase, ListKeep uint32
	MsgFirst, MsgCount uint32
	ListWhy, ListCount uint32
	// Reply is a response's message, its digests as numbers, or ReplyWhy,
	// interned, says why there is none.
	Reply                ReplyKind
	ReplyHasID           bool
	ReplyID, ReplyDigest uint64
	ReplyWhy             uint32

	// messages carries a request's entries from FromRecord to AppendRecord,
	// which moves them into Index.Messages and clears it. They are encoded
	// as the index file holds them, in a string, so two bodies compare by
	// what they hold.
	messages string
}

// ThreadKind is the provider thread a request names.
type ThreadKind uint8

const (
	ThreadNone ThreadKind = iota
	ThreadCreate
	ThreadContinue
)

// ListKind is how a request's message list is written.
type ListKind uint8

const (
	ListAbsent ListKind = iota
	ListWhole
	ListRelative
	ListUnavailable
)

// ReplyKind is what a response says of its reply.
type ReplyKind uint8

const (
	ReplyAbsent ReplyKind = iota
	ReplyEntry
	ReplyUnavailable
)

// Message is one entry of a request's message list: the digests of the id
// the runtime sent, when it sent one, and of the message's form, as the
// numbers their sixteen hexadecimal characters spell.
type Message struct {
	HasID  bool
	ID     uint64
	Digest uint64
}

// BlockKind classifies a joinable content block.
type BlockKind uint8

const (
	BlockUnknown BlockKind = iota
	BlockToolUse
	BlockToolResult
	// BlockText is visible message text.
	BlockText
	// BlockThinking is reasoning content attached to a model response.
	BlockThinking
	// BlockOther is any other content element: an image, a document, a
	// runtime-specific block. It is recorded so the content array's shape stays
	// faithful, because block positions are how a step is located inside a
	// record.
	BlockOther
	// BlockChanges is a data element that is a workspace change record: a
	// landed change record's own body, or the runtime's own patch carried
	// beside its tool result. Name holds the record's identity. Counted as a
	// change, never as a step.
	BlockChanges
)

// Block is one joinable content block.
//
// Blocks are indexed separately rather than folded into Entry because a single
// record can carry several - a line usually holds one content block, but not
// always - and collapsing them would silently drop tool ids and break the join
// they exist to serve.
type Block struct {
	Entry  uint32 // index into Index.Entries
	Ord    uint32 // position within the record's content array
	Kind   BlockKind
	ToolID uint32 // interned tool_use id
	Name   uint32 // interned tool name, for tool_use; the record's identity, for changes
	// Adds and Dels are the lines a change record's diffs add and remove,
	// summed over its files; zero for every other kind.
	Adds uint32
	Dels uint32
	// Server and ServerTool are the MCP server and tool a tool_use block's
	// name addresses, interned, where the adapter could split the name.
	Server     uint32
	ServerTool uint32
}
