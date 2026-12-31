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
	"errors"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/parse"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/view"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionview"
)

const helperPath = "/root/helper"

// notice is the line that says a thread was started, or that it ended.
func notice(kind, id, thread, path string) string {
	return shown(`{"type":"SubAgentActivity","id":"`+id+`","kind":"`+kind+`","agent_thread_id":"`+thread+`","agent_path":"`+path+`"}`) + "\n"
}

// answer is the note a started thread sends back, with its author's path.
func answer(id, author string) string {
	return item(`"type":"agent_message","id":"`+id+`","author":"`+author+`","recipient":"/root",`+
		`"content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER\nPayload:\n7"}]`) + "\n"
}

// landedByID is every landed record of a session that has an id, by it.
func landedByID(t *testing.T, zone *storage.Zone, session string) map[string]*sessiondata.Record {
	t.Helper()
	files, err := storage.LandedFiles(zone, session)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*sessiondata.Record{}
	for _, f := range files {
		in, err := os.Open(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := sessiondata.NewReader(in)
		if err != nil {
			t.Fatal(err)
		}
		for {
			rec, err := r.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if rec.ID != "" {
				out[rec.ID] = rec
			}
		}
		in.Close()
	}
	return out
}

// builtDoc parses what has landed and gives the conversation a reader is
// given.
func builtDoc(t *testing.T, zone *storage.Zone, session string) *sessionview.Conversation {
	t.Helper()
	if _, err := parse.Session(zone, parse.Options{Conversation: session, Session: session}); err != nil {
		t.Fatal(err)
	}
	c, err := view.New(zone, nil).Load(session)
	if err != nil {
		t.Fatal(err)
	}
	d, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func openOf(d *sessionview.Conversation, kind string) (n int) {
	for _, u := range d.Unresolved {
		if u.Kind == kind && u.State == "open" {
			n++
		}
	}
	return n
}

// An answer is joined to its thread from the file the answer lies in. The
// thread's own file is not needed to say which thread the answer came from:
// it can appear passes later. Until then the answer names a stream that has
// not landed, which is an open reference, and the join is made when it
// lands.
//
// The notices lie before the window that holds the answer here, so the lines
// before a window are read too.
func TestCollectJoinsAnAnswerBeforeItsThreadLands(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	root := newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"})
	root.write(notice("started", "call_9", childID, helperPath))
	root.write(notice("completed", "subagent-completed-1", childID, helperPath))
	if st := collect(t, src, zone, 0); !st.Complete() || st.SourcesLanded != 1 {
		t.Fatalf("the first pass: %+v", st)
	}

	root.write(answer("am_1", helperPath))
	if st := collect(t, src, zone, 0); !st.Complete() || st.SourcesLanded != 1 {
		t.Fatalf("the second pass: %+v", st)
	}
	rec := landedByID(t, zone, rootID)["am_1"]
	if rec == nil || rec.Trigger != model.TriggerNotification || rec.Child != childID || len(rec.Flags) != 0 {
		t.Fatalf("the answer, read a pass after its notices and before its thread: %+v", rec)
	}
	if d := builtDoc(t, zone, rootID); openOf(d, "notified_child") == 0 {
		t.Fatalf("an answer of a thread that has not landed is no open reference: %+v", d.Unresolved)
	}

	newThread(t, src, rollout("2026/12/02", childID),
		meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: helperPath}).add(1)
	if st := collect(t, src, zone, 0); !st.Complete() || st.SourcesLanded != 1 {
		t.Fatalf("the third pass: %+v", st)
	}
	d := builtDoc(t, zone, rootID)
	if n := openOf(d, "notified_child"); n != 0 {
		t.Fatalf("%d answers are still open after the thread landed: %+v", n, d.Unresolved)
	}
	reports := 0
	for _, rel := range d.Relations {
		if rel.Type == model.RelReports && rel.To == "stream/"+childID {
			reports++
		}
	}
	// The notice that the thread ended, and its answer.
	if reports != 2 {
		t.Fatalf("%d reports to the thread, want 2: %+v", reports, d.Relations)
	}
}

// Only a notice of the thread's own names a thread it started. Without one,
// an answer says no thread, and is material put into the context.
func TestCollectJoinsAnAnswerOnlyByANoticeOfItsOwnThread(t *testing.T) {
	// A notice of another thread, as Codex writes one into the file of the
	// thread that asked for a review.
	mirrored := envelope("event_msg", `{"type":"item_completed","thread_id":"`+otherID+`","turn_id":"`+turnID+`","item":`+
		`{"type":"SubAgentActivity","id":"call_9","kind":"started","agent_thread_id":"`+childID+`","agent_path":"`+helperPath+`"}}`) + "\n"
	for name, tc := range map[string]struct {
		lines string
		child string
	}{
		"a notice":         {notice("started", "call_9", childID, helperPath), childID},
		"both notices":     {notice("started", "call_9", childID, helperPath) + notice("completed", "done_1", childID, helperPath), childID},
		"no notice":        {"", ""},
		"another path":     {notice("started", "call_9", childID, "/root/other"), ""},
		"another thread's": {mirrored, ""},
		"one path, two threads": {notice("started", "call_9", childID, helperPath) +
			notice("started", "call_10", nestedID, helperPath), ""},
		"a kind not measured": {notice("interacted", "call_9", childID, helperPath), ""},
	} {
		src, zone := t.TempDir(), storage.NewZone(t.TempDir())
		root := newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"})
		root.write(tc.lines + answer("am_1", helperPath))
		collect(t, src, zone, 0)
		rec := landedByID(t, zone, rootID)["am_1"]
		switch {
		case rec == nil:
			t.Fatalf("%s: the answer did not land", name)
		case tc.child != "" && (rec.Trigger != model.TriggerNotification || rec.Child != tc.child):
			t.Errorf("%s: the answer names %q by %q, want %q", name, rec.Child, rec.Trigger, tc.child)
		case tc.child == "" && (rec.Trigger != "" || rec.Child != "" || len(rec.Flags) != 1 || rec.Flags[0] != "injected"):
			t.Errorf("%s: the answer is %+v, want material put into the context", name, rec)
		}
	}
}

// A thread's file begins with lines Codex copied from the thread that started
// it. A notice among them says what that thread started, and names nothing
// this one did.
func TestCollectJoinsNoAnswerByACopiedNotice(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	child := newThread(t, src, rollout("2026/12/02", childID),
		meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/second", OwnFrom: 2})
	// The copied line names no thread of its own here, so nothing but its
	// place says it is a copy.
	child.write(envelope("event_msg", `{"type":"item_completed","turn_id":"`+turnID+`","item":`+
		`{"type":"SubAgentActivity","id":"call_9","kind":"started","agent_thread_id":"`+nestedID+`","agent_path":"`+helperPath+`"}}`) + "\n")
	child.write(answer("am_1", helperPath))
	collect(t, src, zone, 0)
	rec := landedByID(t, zone, rootID)["am_1"]
	if rec == nil || rec.Child != "" || rec.Trigger != "" {
		t.Fatalf("the note, after a copied notice of its author's path: %+v", rec)
	}
}

// What a reader is given for the three things only one record says: a script
// that threw is a failed step, what a tool said to the person is a message
// beside that tool's step, and what an agent sends while it works is no
// report. The message and the call it came from share an id, and neither
// takes the other's place.
func TestCollectShowsAFailedScriptAMessageAndNoEarlyReport(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	root := newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"})
	root.write(envelope("event_msg", `{"type":"task_started","turn_id":"`+turnID+`"}`) + "\n")
	root.write(item(`"type":"custom_tool_call","id":"ctc_1","call_id":"call_1","name":"exec","input":"throw 1"`) + "\n")
	root.write(item(`"type":"custom_tool_call_output","id":"out_1","call_id":"call_1","output":[{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\nOutput:\n"},{"type":"input_text","text":"Script error:\n1"}]`) + "\n")
	root.write(item(`"type":"function_call","id":"fc_2","call_id":"call_2","name":"send_message_to_user_async","arguments":"{\"message\":\"half done\"}"`) + "\n")
	root.write(shown(`{"type":"AgentMessage","id":"call_2","content":[{"type":"Text","text":"half done"}],"phase":"final_answer","delivery":"async"}`) + "\n")
	root.write(item(`"type":"function_call_output","id":"out_2","call_id":"call_2","output":"{\"accepted\":true}"`) + "\n")
	root.write(notice("started", "call_9", childID, helperPath))
	root.write(item(`"type":"agent_message","id":"am_1","author":"`+helperPath+`","recipient":"/root",`+
		`"content":[{"type":"input_text","text":"Message Type: MESSAGE\nPayload:\nhalf"}]`) + "\n")
	root.write(answer("am_2", helperPath))
	newThread(t, src, rollout("2026/12/01", childID), meta{ID: childID, SessionID: rootID, Origin: "subagent", Parent: rootID, Agent: helperPath})
	if st := collect(t, src, zone, 0); !st.Complete() {
		t.Fatalf("the pass: %+v", st)
	}
	d := builtDoc(t, zone, rootID)

	failed := map[string]*bool{}
	for _, n := range kindIn(d, model.KindTool) {
		failed[n.Name] = n.Failed
	}
	if f, ok := failed["exec"]; !ok || f == nil || !*f {
		t.Errorf("the script that threw: %v", failed)
	}
	if f, ok := failed["send_message_to_user_async"]; !ok || f != nil {
		t.Errorf("the tool that spoke to the person: %v", failed)
	}
	if said := kindIn(d, model.KindMessageAssistant); len(said) != 1 || said[0].Text != "half done" {
		t.Errorf("messages: %+v", said)
	}
	var reports []string
	for _, rel := range d.Relations {
		if rel.Type == model.RelReports {
			reports = append(reports, rel.To)
		}
	}
	if !reflect.DeepEqual(reports, []string{"stream/" + childID}) {
		t.Errorf("reports: %v", reports)
	}
}
