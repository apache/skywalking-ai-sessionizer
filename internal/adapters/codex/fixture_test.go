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

package codex_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/internal/parse"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/verify"
	"github.com/apache/skywalking-ai-sessionizer/internal/view"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionview"
)

// The fixture is one session written by hand, in the shapes measured in
// Codex's own files. Its headers name Codex 0.180, the first version read:
// every key and every nesting is one measured in Codex's own files, and every
// value is made up. No measured file is kept here, since a thread's file holds
// what a person and their tools wrote.
//
// It has three threads. The thread a person started runs four turns: one with
// reasoning, a tool and an agent it starts; one an error ends; one that takes
// the agent's report; and one the person stops. The second thread is that
// agent's. It begins with a copy of the first thread's history, as Codex 0.180
// writes one, and its header says so. The third is a thread Codex started by
// itself to review a step: it answers while the first turn's tool call waits
// for its result.
const (
	fixtures     = "testdata"
	fixSession   = "01a00000-0000-7000-8000-0000000000f1"
	fixAgent     = "01a00000-0000-7000-8000-0000000000f2"
	fixReview    = "01a00000-0000-7000-8000-0000000000f3"
	fixErrorTurn = "01a00000-0000-7000-8000-0000000000e2"
	fixStopTurn  = "01a00000-0000-7000-8000-0000000000e4"
	// 48 records of the three threads, the session's name, and what
	// started the review thread.
	fixRecords    = 56
	fixName       = "Fix test_mean"
	fixSpawnCall  = "tool/call_2"
	fixShellCall  = "tool/call_1"
	fixServerCall = "tool/call_c1"
)

// landedFixture is the fixture collected and parsed once.
func landedFixture(t *testing.T) (*storage.Zone, *sessionview.Conversation) {
	t.Helper()
	zone := storage.NewZone(t.TempDir())
	if st := collect(t, fixtures, zone, 0); !st.Complete() || st.Sessions != 1 || st.SourcesLanded != 3 || st.Records != fixRecords {
		t.Fatalf("the pass: %+v", st)
	}
	parseFixture(t, zone)
	return zone, docOf(t, zone)
}

func parseFixture(t *testing.T, zone *storage.Zone) *parse.Round {
	t.Helper()
	res, err := parse.Session(zone, parse.Options{Conversation: fixSession, Session: fixSession})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// docOf is the conversation as a reader is given it, verified.
func docOf(t *testing.T, zone *storage.Zone) *sessionview.Conversation {
	t.Helper()
	c, err := view.New(zone, nil).Load(fixSession)
	if err != nil {
		t.Fatal(err)
	}
	d, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary.State != sessionview.StateVerified || len(d.Summary.Problems) > 0 {
		t.Fatalf("%s %v", d.Summary.State, d.Summary.Problems)
	}
	return d
}

// flat is every node of a document, with the talk and the run that hold it.
type placed struct {
	sessionview.Node
	talk, run string
}

func flat(d *sessionview.Conversation) []placed {
	var out []placed
	var walk func(ns []sessionview.Node, talk, run string)
	walk = func(ns []sessionview.Node, talk, run string) {
		for _, n := range ns {
			switch n.Kind {
			case model.KindTalk:
				talk = n.ID
			case model.KindRun:
				run = n.ID
			}
			out = append(out, placed{Node: n, talk: talk, run: run})
			walk(n.Children, talk, run)
		}
	}
	walk(d.Talks, "", "")
	walk(d.Loose, "", "")
	return out
}

func kindIn(d *sessionview.Conversation, kind string) []placed {
	var out []placed
	for _, n := range flat(d) {
		if n.Kind == kind {
			out = append(out, n)
		}
	}
	return out
}

// The fixture lands, verifies and parses into one conversation of three
// streams. A second pass and a second parse find nothing new.
func TestFixtureLandsAndParsesTwice(t *testing.T) {
	zone, d := landedFixture(t)
	want := map[string]int{
		"session": 1, "stream": 3, "epoch": 3, "segment": 1, "talk": 6, "run": 6,
		"message.external": 4, "message.assistant": 3, "thinking": 2, "tool": 2,
		"agent.call": 1, "agent.launch_ack": 1, "agent.output": 2, "context.injection": 3,
		"runtime.notification": 2,
		"error.api":            1, "control.notice": 1, "control.permission": 1, "turn.duration": 4,
	}
	if !reflect.DeepEqual(d.Summary.Kinds, want) {
		t.Errorf("kinds\n got %v\nwant %v", d.Summary.Kinds, want)
	}
	// The conversation is named by the latest name Codex's index gives the
	// thread a person started. A name it gives another thread names nothing.
	if d.Summary.Title != fixName {
		t.Errorf("title = %q, want %q", d.Summary.Title, fixName)
	}
	// No model call is written: no item names the response it came from.
	if n := d.Summary.Kinds[model.KindLLMCall]; n != 0 {
		t.Errorf("%d model calls", n)
	}
	rep, err := verify.Session(zone, fixSession)
	// Three threads, the files of the session's name, and the file that says
	// what started the review thread. Each is checked as a sequence of its
	// own.
	if err != nil || rep.Problems != 0 || rep.Records != fixRecords || len(rep.Streams) != 5 {
		t.Fatalf("verify: %v %+v", err, rep)
	}
	first, _ := json.Marshal(d)

	if st := collect(t, fixtures, zone, 0); st.Records != 0 || len(st.Changed) != 0 {
		t.Fatalf("the second pass landed again: %+v", st)
	}
	if res := parseFixture(t, zone); res.Changed() {
		t.Error("a second parse with nothing new wrote a round")
	}
	if again, _ := json.Marshal(docOf(t, zone)); !bytes.Equal(first, again) {
		t.Error("the conversation changed with nothing new")
	}
}

// What a person typed opens a talk, one for each turn of the thread a person
// started. A thread Codex started is one talk, and the item that carries what
// it was sent is no person's words.
func TestAPersonsWordsOpenATalk(t *testing.T) {
	_, d := landedFixture(t)
	inputs := kindIn(d, model.KindMessageExternal)
	talks := map[string]bool{}
	for _, in := range inputs {
		if in.Stream != storage.StreamMain {
			t.Errorf("%s is an input of stream %s", in.ID, in.Stream)
		}
		talks[in.talk] = true
	}
	if len(inputs) != 4 || len(talks) != 4 {
		t.Fatalf("%d inputs in %d talks, want 4 in 4", len(inputs), len(talks))
	}
	perStream := map[string]int{}
	for _, tk := range kindIn(d, model.KindTalk) {
		perStream[tk.Stream]++
	}
	if want := map[string]int{storage.StreamMain: 4, fixAgent: 1, fixReview: 1}; !reflect.DeepEqual(perStream, want) {
		t.Errorf("talks by stream: %v, want %v", perStream, want)
	}
}

// The call that started an agent is joined to the agent's stream by the notice
// that names both. Its own result says only that the agent started, so it is
// an acknowledgement and nothing is drawn back from the agent's output to the
// call. A thread Codex started to review a step is named by no record of the
// thread it came from. Its own header says which thread started it, so it is
// joined to the session, and no call is guessed for it.
func TestACallStartsItsThread(t *testing.T) {
	_, d := landedFixture(t)
	calls := kindIn(d, model.KindAgentCall)
	if len(calls) != 1 || calls[0].ID != fixSpawnCall || calls[0].Stream != storage.StreamMain {
		t.Fatalf("agent calls: %+v", calls)
	}
	if n := len(kindIn(d, model.KindAgentLaunchAck)); n != 1 {
		t.Errorf("launch acknowledgements: %d", n)
	}
	starts, returns := map[string]string{}, 0
	for _, rel := range d.Relations {
		switch rel.Type {
		case model.RelStarts:
			starts[rel.From] = rel.To
		case model.RelResultOf:
			returns++
		}
	}
	if want := map[string]string{fixSpawnCall: "stream/" + fixAgent}; !reflect.DeepEqual(starts, want) {
		t.Errorf("starts: %v, want %v", starts, want)
	}
	if returns != 0 {
		t.Errorf("%d result_of relation(s): an acknowledgement was read as what the agent produced", returns)
	}
	parents := map[string]string{}
	for _, s := range d.Streams {
		parents[s.Name] = s.Parent
	}
	if want := map[string]string{storage.StreamMain: "", fixAgent: storage.StreamMain, fixReview: ""}; !reflect.DeepEqual(parents, want) {
		t.Errorf("parents: %v, want %v", parents, want)
	}
	if len(d.Unresolved) != 0 {
		t.Errorf("unresolved: %+v", d.Unresolved)
	}
}

// An agent that finished reports to the thread that started it, twice. The
// notice that its thread ended names the thread. The note with what it sent
// back names its path, which the header of its thread holds too. Each is a
// notification joined to the agent's stream with no inference, in the turn
// that was waiting.
func TestAnAgentReportsToTheThreadThatStartedIt(t *testing.T) {
	_, d := landedFixture(t)
	const sentBack = "Message Type: FINAL_ANSWER\nTask name: /root\nSender: /root/fixer\nPayload:\nFixed the mean."
	said := map[string]placed{}
	for _, n := range kindIn(d, model.KindRuntimeNotification) {
		if n.Stream != storage.StreamMain {
			t.Errorf("%s is a notification of stream %s", n.ID, n.Stream)
		}
		said[n.Text] = n
	}
	ended, answer := said["/root/fixer\ncompleted"], said[sentBack]
	if len(said) != 2 || ended.ID == "" || answer.ID == "" || ended.run != answer.run {
		t.Fatalf("notifications: %+v", said)
	}
	reports := map[string]bool{}
	for _, rel := range d.Relations {
		if rel.Type != model.RelReports {
			continue
		}
		if rel.To != "stream/"+fixAgent || rel.Quality != model.ExactUnique {
			t.Errorf("reports: %+v", rel)
		}
		reports[rel.From] = true
	}
	if want := map[string]bool{ended.ID: true, answer.ID: true}; !reflect.DeepEqual(reports, want) {
		t.Errorf("reports from %v, want %v", reports, want)
	}
	// The task the agent was given is no report. It was put into the
	// agent's own context.
	for _, n := range kindIn(d, model.KindContextInjection) {
		if n.Text == sentBack {
			t.Errorf("%s: what the agent sent back is also an injection", n.ID)
		}
	}
}

// What started a review thread is landed once, beside the thread's own lines,
// from what its header says. A thread a call started gets none: the notice of
// that call names it.
func TestAReviewThreadSaysWhatStartedIt(t *testing.T) {
	zone, _ := landedFixture(t)
	files, err := storage.LandedFiles(zone, fixSession)
	if err != nil {
		t.Fatal(err)
	}
	beside := map[string]int{}
	var said *sessiondata.Record
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f.Path), "transcript-") {
			continue
		}
		beside[f.Stream]++
		if f.Stream != fixReview {
			continue
		}
		in, err := os.Open(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := sessiondata.NewReader(in)
		if err != nil {
			t.Fatal(err)
		}
		if h := r.Header(); h.Kind != sessiondata.KindAgentMeta || h.Stream != fixReview {
			t.Errorf("header: %+v", h)
		}
		if said, err = r.Next(); err != nil {
			t.Fatal(err)
		}
		_ = in.Close()
	}
	if want := map[string]int{storage.StreamMain: 1, fixReview: 1}; !reflect.DeepEqual(beside, want) {
		t.Fatalf("files beside a transcript: %v, want %v", beside, want)
	}
	if said.Child != fixReview || said.StartedBy != storage.StreamMain || said.From != sessiondata.FromRuntime ||
		said.ID != "" || said.Time != "" || len(said.Parts) != 1 {
		t.Fatalf("the record: %+v", said)
	}
	want := `{"id":"` + fixReview + `","parent_thread_id":"` + fixSession + `","thread_source":"guardian_review"}`
	if got := said.Parts[0]; got.Kind != sessiondata.PartData || string(got.Data) != want {
		t.Errorf("it holds %s as %s, want %s", got.Data, got.Kind, want)
	}
}

// A tool call and its result are one step, joined by the call's id, in the
// thread that made the call. A tool an MCP server gives names the server.
func TestToolsJoinTheirResults(t *testing.T) {
	_, d := landedFixture(t)
	tools := map[string]placed{}
	for _, n := range kindIn(d, model.KindTool) {
		tools[n.ID] = n
	}
	if len(tools) != 2 {
		t.Fatalf("tools: %v", tools)
	}
	attrs := func(id string) map[string]any {
		var a map[string]any
		if err := json.Unmarshal(tools[id].Attrs, &a); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return a
	}
	if a := attrs(fixShellCall); a["result"] != "available" || a["result_join"] != model.ExactUnique || tools[fixShellCall].Stream != storage.StreamMain {
		t.Errorf("%s: %v in %s", fixShellCall, a, tools[fixShellCall].Stream)
	}
	if a := attrs(fixServerCall); a["mcp_server"] != "files" || a["mcp_tool"] != "read" || a["result_join"] != model.ExactUnique ||
		tools[fixServerCall].Stream != fixAgent {
		t.Errorf("%s: %v in %s", fixServerCall, a, tools[fixServerCall].Stream)
	}
}

// A turn an error ended holds an error step and no measure of its own. A turn
// the person stopped holds a notice. Each stays in the talk its prompt opened.
func TestATurnThatDidNotFinish(t *testing.T) {
	_, d := landedFixture(t)
	only := func(kind, turn string) placed {
		t.Helper()
		ns := kindIn(d, kind)
		if len(ns) != 1 || ns[0].talk != "talk/main/"+turn {
			t.Fatalf("%s: %+v, want one in the talk of turn %s", kind, ns, turn)
		}
		return ns[0]
	}
	failed := only(model.KindErrorAPI, fixErrorTurn)
	only(model.KindControlNotice, fixStopTurn)
	for _, m := range kindIn(d, model.KindTurnDuration) {
		if m.run == failed.run {
			t.Errorf("the turn an error ended has a measure of its own: %s", m.ID)
		}
	}
}

// What a review decided is a step of the review's own stream, in the turn
// that decided it. Codex writes the answer twice, and it is one step: no
// message of the reviewer stands beside it. The decision is the model's
// response too, so the last one is what the review stream returned.
func TestAReviewsDecisionIsAStep(t *testing.T) {
	_, d := landedFixture(t)
	decided := kindIn(d, model.KindControlPermission)
	if len(decided) != 1 || decided[0].Stream != fixReview {
		t.Fatalf("decisions: %+v, want one in stream %s", decided, fixReview)
	}
	said := 0
	for _, m := range kindIn(d, model.KindMessageAssistant) {
		if m.Stream == fixReview && m.run == decided[0].run {
			said++
		}
	}
	if said != 0 {
		t.Errorf("%d message(s) of the reviewer in the run that decided, want none", said)
	}
	returned := 0
	for _, o := range kindIn(d, model.KindAgentOutput) {
		if o.Stream == fixReview && o.Ref != nil && decided[0].Ref != nil && o.Ref.Seq == decided[0].Ref.Seq && o.Ref.Row == decided[0].Ref.Row {
			returned++
		}
	}
	if returned != 1 {
		t.Errorf("%d output step(s) of the review stream read from the decision, want 1", returned)
	}
}

// A review's decision is joined to the call it was made about: the one call
// of the thread that started the review that was waiting for its result when
// the review answered. No record names that call, so the join is an inference
// and says so.
func TestAReviewsDecisionIsJoinedToItsCall(t *testing.T) {
	_, d := landedFixture(t)
	decided := kindIn(d, model.KindControlPermission)
	if len(decided) != 1 {
		t.Fatalf("decisions: %+v", decided)
	}
	var joins []sessionview.Relation
	for _, rel := range d.Relations {
		if rel.Type == model.RelDecides {
			joins = append(joins, rel)
		}
	}
	if len(joins) != 1 || joins[0].From != decided[0].ID || joins[0].To != fixShellCall ||
		joins[0].Quality != model.StrongInference {
		t.Fatalf("decides: %+v, want one from %s to %s", joins, decided[0].ID, fixShellCall)
	}
}

// The landed session says where it worked, which asz server asks before it
// judges a conversation.
func TestFixtureWorkedOutsideTheRoot(t *testing.T) {
	zone, _ := landedFixture(t)
	if o, err := codex.LandedOrigin(zone, fixSession); err != nil || o != codex.OriginOutside {
		t.Fatalf("origin = %q, %v", o, err)
	}
}
