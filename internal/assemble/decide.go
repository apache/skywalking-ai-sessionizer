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

package assemble

import (
	"github.com/apache/skywalking-ai-sessionizer/internal/index"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionflow"
)

// Why a decision was joined to its call, and why one was not.
const (
	decidesInRecord = "the record of the call says what was decided on it"
	decidesVia      = "the one call that was waiting for its result from before the review began until this was decided"
	decidedKind     = "decided_step"
	decidedNoStream = "the stream this was decided in names no one stream that started it"
	decidedNoTime   = "this decision carries no time"
	decidedNoRun    = "this decision lies in no run, so nothing says when its review began"
	decidedNone     = "no call of the stream that started this one was waiting for its result from before the review began until this was decided"
	decidedNotYet   = "a call of the stream that started this one has no result landed, so nothing says whether it was waiting when this was decided"
	decidedSeveral  = "several calls of the stream that started this one were waiting for their results from before the review began until this was decided, and none is chosen"
	decidedInMany   = "the record this was decided in holds several calls, and none is chosen"
)

// emitDecisionRelations joins each permission decision to the call it was
// made about.
//
// A runtime can ask a reviewer whether a step may run, and the reviewer works
// in a stream of its own. The decision is then a step of that stream and the
// call a step of another, and no record names both. Two things are known.
// The reviewer's stream says which stream started it. And every record says
// when it was written. A call that is asked about waits: its use is written,
// the review runs, and its result is written after the answer. So the call a
// decision is about is one of the starting stream whose use is not later
// than the beginning of the review and whose result is not earlier than the
// decision.
//
// The review began when the run the decision lies in did: a reviewer's
// stream can hold many reviews, each a run, so the beginning of the stream
// says it for the first alone. The use was compared with the decision
// before. A call written while the review ran then passed, and it cannot be
// what the review was asked about. It happens when a script has returned and
// a command it left running is reviewed: no call waits, and the next call of
// the stream is written before the answer. Such a decision stays open.
//
// Measured on the one runtime that records a decision so, Codex, over 3,599
// decisions of 494 review threads: 3,585 have exactly one such call, 14 have
// none, and none has several. Compared with the decision, one more was
// joined, to a call written 621 milliseconds after its review began. A
// reviewer measured 7 such of 246, written 42 to 3,909 milliseconds after.
// A review took under 5 seconds in 3,160 of the 3,586 and under 30 in all.
//
// It is an inference from times and is written as one, never as exact. With
// several calls waiting nothing says which was asked about, and none is
// chosen. With none, that is said too.
//
// Only a call whose result has landed is joined. The two streams are landed
// from two sources and one can be ahead of the other, so a call with no
// result yet may have one that was written before the decision. When such a
// call is all there is, that is what the open reference says, and the join
// is written in the round the result lands in.
//
// A call written with its result in one record was never seen waiting, and
// is not read: the record says when the call ended and not when it began.
//
// One decision needs none of this. A runtime can ask a person instead of a
// reviewer, and then write the call and what the person decided in one
// record. That record names both ends, so the join is exact, and it is
// looked for first: such a decision lies in the stream of its call, which no
// stream started for a review, and the rule above would find it no call.
func (b *builder) emitDecisionRelations() {
	var timed map[uint32][]*toolUse
	var began map[runKey]int64
	for _, i := range b.canonical {
		e := &b.ix.Entries[i]
		if !e.Flags.Has(index.FlagPermission) {
			continue
		}
		id := sessionflow.RefID("permission", ref(e))
		if _, ok := b.nodes[id]; !ok {
			continue
		}
		switch t, several := b.callIn(e); {
		case t != nil:
			b.relate(model.RelDecides, id, t.NodeID, model.ExactUnique, decidesInRecord, ref(e))
			continue
		case several:
			// The decision is on one of the record's own calls. The times
			// of another stream's calls say nothing about which, and read
			// all the same, they joined it to a call it was not about.
			b.open(decidedKind, id, decidedInMany)
			continue
		}
		starter, ok := b.oneStarter(e.Stream)
		if !ok {
			b.open(decidedKind, id, decidedNoStream)
			continue
		}
		if e.TS == 0 {
			b.open(decidedKind, id, decidedNoTime)
			continue
		}
		if timed == nil {
			timed, began = b.timedCalls(), b.runsBegan()
		}
		// The decision has a time and lies in the run, so a run it names
		// has a beginning.
		asked, ok := began[runKey{e.Stream, b.runFor(e)}]
		if !ok {
			b.open(decidedKind, id, decidedNoRun)
			continue
		}
		var found []*toolUse
		notYet := false
		for _, t := range timed[starter] {
			switch {
			case t.Use.TS > asked:
			case t.Result == nil:
				notYet = true
			case e.TS <= t.Result.TS:
				found = append(found, t)
			}
		}
		switch {
		case len(found) == 1:
			t := found[0]
			b.relate(model.RelDecides, id, t.NodeID, model.StrongInference, decidesVia,
				ref(e), ref(t.Use), ref(t.Result))
		case len(found) > 1:
			b.open(decidedKind, id, decidedSeveral)
		case notYet:
			b.open(decidedKind, id, decidedNotYet)
		default:
			b.open(decidedKind, id, decidedNone)
		}
	}
}

// callIn is the call a record holds, when it holds exactly one and a step was
// written for it. A record that holds several says which of them was decided
// on nowhere, so none is chosen, and several says so: a record with no call
// and one with too many are not the same case.
func (b *builder) callIn(e *index.Entry) (call *toolUse, several bool) {
	var found *toolUse
	for _, blk := range b.blocksOf(e) {
		if blk.Kind != index.BlockToolUse {
			continue
		}
		t := b.toolByID[blk.ToolID]
		if t == nil || t.Use != e {
			continue
		}
		if _, written := b.nodes[t.NodeID]; !written {
			continue
		}
		if found != nil {
			return nil, true
		}
		found = t
	}
	return found, false
}

// oneStarter is the stream that started a stream, when its landed records
// name exactly one and that one has landed.
func (b *builder) oneStarter(stream uint32) (uint32, bool) {
	var starter uint32
	for _, p := range b.startedBy[stream] {
		if starter != 0 && p != starter {
			return 0, false
		}
		starter = p
	}
	if _, landed := b.byStream[starter]; starter == 0 || !landed {
		return 0, false
	}
	return starter, true
}

// runsBegan is when each run of each stream began: the time of its earliest
// record that has one. A run id is not unique across streams, so it is kept
// by stream. A record that names no run is in none here.
func (b *builder) runsBegan() map[runKey]int64 {
	out := map[runKey]int64{}
	for _, i := range b.canonical {
		e := &b.ix.Entries[i]
		run := b.runFor(e)
		if run == 0 || e.TS == 0 {
			continue
		}
		k := runKey{e.Stream, run}
		if at, ok := out[k]; !ok || e.TS < at {
			out[k] = e.TS
		}
	}
	return out
}

// timedCalls is, for each stream, its calls that say when they began: a use
// with a time and a step written for it. A call's result, when it has one,
// is one record other than the use, and has a time too. A call whose result
// is in the record of its use, or has no time, or is one of several, cannot
// say how long it waited and is left out.
func (b *builder) timedCalls() map[uint32][]*toolUse {
	out := map[uint32][]*toolUse{}
	for _, t := range b.toolByID {
		if t.Use == nil || t.Use.TS == 0 || t.Ambiguous || t.Stream == nil {
			continue
		}
		if t.Result != nil && (t.Result == t.Use || t.Result.TS == 0) {
			continue
		}
		if _, written := b.nodes[t.NodeID]; !written {
			continue
		}
		out[t.Stream.ID] = append(out[t.Stream.ID], t)
	}
	return out
}
