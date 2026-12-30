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
	"reflect"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// second is a record time, that many seconds into a minute.
func second(s string) string { return "2026-12-01T10:00:" + s + "Z" }

// review is one review in a stream of its own: when its run began, when it
// decided, and what its records say. A run that names no beginning has no
// record with a time but the decision, so it began when it decided.
type review struct {
	askedAt, decidedAt string
	// unnamed leaves out the sidecar that names main as the stream that
	// started the reviewer's, and noRun the run of the reviewer's records.
	unnamed, noRun bool
}

// reviewed lands a session whose main stream makes the calls given, each with
// the times of its use and of its result, and a stream "r" that holds the
// review given. A call with no result time has no result landed. It returns
// the calls the decision was joined to, with the quality of each join, and
// why it was joined to none.
//
// It is a Go test because a scenario cannot write it: Claude Code records no
// such decision, and a scenario is run in both formats.
func reviewed(t *testing.T, rv review, calls map[string][2]string) (joined map[string]string, open string) {
	t.Helper()
	f := newHfix(t)
	f.input("main", "r1")
	for tool, at := range calls {
		f.land(transcriptOf("main"), &sessiondata.Record{ID: tool + "-use", From: sessiondata.FromAgent,
			Call: tool + "-call", Run: "r1", Time: second(at[0]), Flags: []string{"finished"},
			Parts: []sessiondata.Part{{Kind: sessiondata.PartCall, ID: tool, Name: "Bash", State: "available"}}})
		if at[1] == "" {
			continue
		}
		f.land(transcriptOf("main"), &sessiondata.Record{ID: tool + "-result", From: sessiondata.FromExternal,
			Run: "r1", Time: second(at[1]),
			Parts: []sessiondata.Part{{Kind: sessiondata.PartResult, Of: tool, Text: "done", State: "available"}}})
	}
	run := "rr"
	if rv.noRun {
		run = ""
	}
	// What the reviewer was asked is the first record of its run.
	f.land(transcriptOf("r"), &sessiondata.Record{ID: "rr-in", From: sessiondata.FromExternal, Run: run, Time: rv.askedAt,
		Flags: []string{"external_input"}, Parts: []sessiondata.Part{{Kind: sessiondata.PartText, Text: "q", State: "available"}}})
	f.land(transcriptOf("r"), &sessiondata.Record{From: sessiondata.FromRuntime, Run: run, Time: rv.decidedAt,
		Flags: []string{"permission"},
		Parts: []sessiondata.Part{{Kind: sessiondata.PartText, Text: "allow", State: "available"}}})
	if !rv.unnamed {
		f.land(&sessiondata.Header{Kind: sessiondata.KindAgentMeta, Session: "s", Stream: "r"},
			&sessiondata.Record{Child: "r", StartedBy: "main", From: sessiondata.FromRuntime})
	}

	res, err := Session(f.ix, Options{Conversation: "s", Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	decisions := 0
	for _, n := range res.Nodes {
		if n.Kind == model.KindControlPermission {
			decisions++
			if n.Stream != "r" {
				t.Errorf("the decision is in stream %q, want r", n.Stream)
			}
		}
	}
	if decisions != 1 {
		t.Fatalf("%d decision steps, want 1", decisions)
	}
	joined = map[string]string{}
	for _, r := range res.Relations {
		if r.Type != model.RelDecides {
			continue
		}
		if !strings.HasPrefix(r.From, "permission/") || len(r.Evidence) != 3 {
			t.Errorf("decides: %+v", r)
		}
		joined[r.To] = r.Quality
	}
	for _, u := range res.Unresolved {
		if u.Kind == decidedKind {
			open = u.Reason
		}
	}
	return joined, open
}

// TestADecisionIsJoinedToTheCallThatWaited. A reviewer decides in a stream
// of its own, and no record names the call it was asked about. The call is
// the one of the stream that started the reviewer's that was waiting for its
// result from before the review began until the decision was made. It is
// joined as an inference. When several waited none is chosen, and when none
// did that is said.
//
// A call written while the review ran was not what the review was asked
// about, though it waits when the decision is made. A script can return and
// leave a command running; that command is reviewed, and the next call is
// written before the answer.
func TestADecisionIsJoinedToTheCallThatWaited(t *testing.T) {
	inference := map[string]string{"tool/t1": model.StrongInference}
	for name, c := range map[string]struct {
		review
		calls  map[string][2]string
		joined map[string]string
		open   string
	}{
		"one call waited": {review: review{decidedAt: second("05")},
			calls: map[string][2]string{"t1": {"04", "09"}, "t2": {"10", "12"}}, joined: inference},
		"decided as the call was written": {review: review{decidedAt: second("04")},
			calls: map[string][2]string{"t1": {"04", "09"}}, joined: inference},
		"decided as the result was written": {review: review{decidedAt: second("09")},
			calls: map[string][2]string{"t1": {"04", "09"}}, joined: inference},
		"decided after the result": {review: review{decidedAt: second("10")},
			calls: map[string][2]string{"t1": {"04", "09"}}, open: decidedNone},
		"decided before the call": {review: review{decidedAt: second("03")},
			calls: map[string][2]string{"t1": {"04", "09"}}, open: decidedNone},
		"two calls waited": {review: review{decidedAt: second("05")},
			calls: map[string][2]string{"t1": {"04", "09"}, "t2": {"03", "06"}}, open: decidedSeveral},
		"the result has not landed": {review: review{decidedAt: second("05")},
			calls: map[string][2]string{"t1": {"04", ""}}, open: decidedNotYet},
		"one call waited and a later one has no result": {review: review{decidedAt: second("05")},
			calls: map[string][2]string{"t1": {"04", "09"}, "t2": {"10", ""}}, joined: inference},
		"the decision carries no time": {review: review{},
			calls: map[string][2]string{"t1": {"04", "09"}}, open: decidedNoTime},
		"nothing names the stream that started the reviewer's": {review: review{unnamed: true, decidedAt: second("05")},
			calls: map[string][2]string{"t1": {"04", "09"}}, open: decidedNoStream},

		// The review began at 05 and decided at 08.
		"the call was written before the review began": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"04", "09"}}, joined: inference},
		"the call was written as the review began": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"05", "09"}}, joined: inference},
		"the call was written while the review ran": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"06", "09"}}, open: decidedNone},
		"one call waited and one was written while the review ran": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"04", "09"}, "t2": {"06", "10"}}, joined: inference},
		"a call with no result was written while the review ran": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"06", ""}}, open: decidedNone},
		"the call ended while the review ran": {review: review{askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"04", "07"}}, open: decidedNone},
		"the decision lies in no run": {review: review{noRun: true, askedAt: second("05"), decidedAt: second("08")},
			calls: map[string][2]string{"t1": {"04", "09"}}, open: decidedNoRun},
	} {
		joined, open := reviewed(t, c.review, c.calls)
		if len(joined) != len(c.joined) || joined["tool/t1"] != c.joined["tool/t1"] || open != c.open {
			t.Errorf("%s: joined %v and open %q, want %v and %q", name, joined, open, c.joined, c.open)
		}
	}
}

// TestAResponseThatIsADecisionIsOneStep. A reviewer's answer is a model's
// response and a decision at once. It is shown once, as the decision: its
// text is no message step beside it, whether the record names a provider
// call or not. It is still the response, so the last one is what the
// reviewer's stream returned. A response that decides nothing is a message,
// as before.
func TestAResponseThatIsADecisionIsOneStep(t *testing.T) {
	for name, c := range map[string]struct {
		call              string
		flags             []string
		decisions, speech int
	}{
		"a decision that names no call": {flags: []string{"permission"}, decisions: 1},
		"a decision that names a call":  {call: "c1", flags: []string{"finished", "permission"}, decisions: 1},
		"a response that names no call": {speech: 1},
		"a response that names a call":  {call: "c1", flags: []string{"finished"}, speech: 1},
	} {
		f := newHfix(t)
		f.input("main", "r1")
		f.land(transcriptOf("main"), &sessiondata.Record{ID: "t1-use", From: sessiondata.FromAgent,
			Call: "t1-call", Run: "r1", Flags: []string{"finished"},
			Parts: []sessiondata.Part{{Kind: sessiondata.PartCall, ID: "t1", Name: "Agent", State: "available"}}})
		f.land(transcriptOf("main"), &sessiondata.Record{ID: "t1-result", From: sessiondata.FromExternal,
			Run: "r1", Child: "r",
			Parts: []sessiondata.Part{{Kind: sessiondata.PartResult, Of: "t1", Text: "done", State: "available"}}})
		f.input("r", "rr")
		f.land(transcriptOf("r"), &sessiondata.Record{ID: "answer", From: sessiondata.FromAgent, Call: c.call, Run: "rr",
			Flags: c.flags,
			Parts: []sessiondata.Part{{Kind: sessiondata.PartText, Text: "allow", State: "available"}}})
		answered := uint64(f.seq)

		res, err := Session(f.ix, Options{Conversation: "s", Session: "s"})
		if err != nil {
			t.Fatal(err)
		}
		decisions, speech, returned := 0, 0, false
		for _, n := range res.Nodes {
			switch {
			case n.Stream != "r":
			case n.Kind == model.KindControlPermission:
				decisions++
			case n.Kind == model.KindMessageAssistant:
				speech++
			case n.Kind == model.KindAgentOutput:
				returned = n.Ref != nil && n.Ref.Seq == answered
			}
		}
		if decisions != c.decisions || speech != c.speech || !returned {
			t.Errorf("%s: %d decision(s), %d message(s), output read from the answer %v; want %d, %d, true",
				name, decisions, speech, returned, c.decisions, c.speech)
		}
	}
}

// TestADecisionWrittenWithItsCallIsJoinedExactly. A runtime can ask a person
// whether a step may run, and write the call and what the person decided in
// one record. That record names both ends, so the decision is joined to its
// call with no inference, in the stream of the call, and nothing is left
// open. Another call that waited at the same time changes nothing. A record
// that holds two calls says which was decided on nowhere, and is joined to
// neither. It is not read by the times of another stream's calls either:
// the decision is on one of its own.
func TestADecisionWrittenWithItsCallIsJoinedExactly(t *testing.T) {
	failed := true
	declined := func(tools ...string) *sessiondata.Record {
		rec := &sessiondata.Record{ID: tools[0] + "-item", From: sessiondata.FromRuntime, Run: "r1",
			Time: second("05"), Flags: []string{"permission"}}
		for _, tool := range tools {
			rec.Parts = append(rec.Parts,
				sessiondata.Part{Kind: sessiondata.PartCall, ID: tool, Name: "Bash", State: "available"},
				sessiondata.Part{Kind: sessiondata.PartResult, Of: tool, Failed: &failed, State: "available"})
		}
		rec.Parts = append(rec.Parts, sessiondata.Part{Kind: sessiondata.PartText, Text: "declined", State: "available"})
		return rec
	}
	for name, c := range map[string]struct {
		tools  []string
		joined map[string]string
		open   string
	}{
		"one call":  {tools: []string{"n1"}, joined: map[string]string{"tool/n1": model.ExactUnique}},
		"two calls": {tools: []string{"n1", "n2"}, joined: map[string]string{}, open: decidedInMany},
	} {
		f := newHfix(t)
		f.input("main", "r1")
		// A call of the exchange that waits across the decision. The rule for
		// a reviewer's decision would choose it, and this one must not.
		f.land(transcriptOf("main"), &sessiondata.Record{ID: "t1-use", From: sessiondata.FromAgent,
			Call: "t1-call", Run: "r1", Time: second("04"), Flags: []string{"finished"},
			Parts: []sessiondata.Part{{Kind: sessiondata.PartCall, ID: "t1", Name: "exec", State: "available"}}})
		f.land(transcriptOf("main"), declined(c.tools...))
		f.land(transcriptOf("main"), &sessiondata.Record{ID: "t1-result", From: sessiondata.FromExternal,
			Run: "r1", Time: second("09"),
			Parts: []sessiondata.Part{{Kind: sessiondata.PartResult, Of: "t1", Text: "aborted", State: "available"}}})

		res, err := Session(f.ix, Options{Conversation: "s", Session: "s"})
		if err != nil {
			t.Fatal(err)
		}
		decisions, tools := 0, 0
		for _, n := range res.Nodes {
			switch {
			case n.Kind == model.KindControlPermission && n.Stream == "main":
				decisions++
			case n.Kind == model.KindTool && strings.HasPrefix(n.ID, "tool/n"):
				tools++
			}
		}
		if decisions != 1 || tools != len(c.tools) {
			t.Fatalf("%s: %d decision step(s) and %d declined call(s), want 1 and %d", name, decisions, tools, len(c.tools))
		}
		joined := map[string]string{}
		for _, r := range res.Relations {
			if r.Type != model.RelDecides {
				continue
			}
			if !strings.HasPrefix(r.From, "permission/") || len(r.Evidence) != 1 || r.Via != decidesInRecord {
				t.Errorf("%s: decides: %+v", name, r)
			}
			joined[r.To] = r.Quality
		}
		open := ""
		for _, u := range res.Unresolved {
			if u.Kind == decidedKind {
				open = u.Reason
			}
		}
		if !reflect.DeepEqual(joined, c.joined) || open != c.open {
			t.Errorf("%s: joined %v and open %q, want %v and %q", name, joined, open, c.joined, c.open)
		}
	}
}
