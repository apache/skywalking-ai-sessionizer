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
	"reflect"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/parse"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/view"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionview"
)

// The review fixture is one session written by hand, in the shape Codex
// 0.180 writes when a person asks it for a review, as "codex review" does.
// Every key and every nesting is one measured in two such sessions, and
// every value is made up.
//
// It has two threads. The thread a person started holds no turn of work: it
// enters the review, and it ends with what the review found. Codex starts a
// thread for the review, and that thread runs two commands. While it runs,
// Codex writes the start of its turn, what it was sent and its two commands
// into the first thread's file too, each naming the review's thread or the
// first thread's turn.
const (
	reviewFixtures = "testdata/review"
	reviewSession  = "01a00000-0000-7000-8000-0000000000f5"
	reviewThread   = "01a00000-0000-7000-8000-0000000000f6"
	// 30 lines of the two threads, the session's name, and what started
	// the review's thread.
	reviewRecords = 32
)

func landedReview(t *testing.T) *sessionview.Conversation {
	t.Helper()
	zone := storage.NewZone(t.TempDir())
	if st := collect(t, reviewFixtures, zone, 0); !st.Complete() || st.Sessions != 1 || st.SourcesLanded != 2 || st.Records != reviewRecords {
		t.Fatalf("the pass: %+v", st)
	}
	if _, err := parse.Session(zone, parse.Options{Conversation: reviewSession, Session: reviewSession}); err != nil {
		t.Fatal(err)
	}
	c, err := view.New(zone, nil).Load(reviewSession)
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

// What the review did is the review's. The thread that asked holds a copy
// of each of its commands under the command's own id, and read as that
// thread's own, the copy landed first and took the step from the thread
// that ran the command. The review's turn, written there too, was a turn
// of the asking thread with nothing in it.
func TestAReviewsWorkStaysInItsThread(t *testing.T) {
	d := landedReview(t)
	steps := map[string][]string{}
	for _, n := range flat(d) {
		switch n.Kind {
		case model.KindTool, model.KindMessageExternal, model.KindMessageAssistant, model.KindTurnDuration, model.KindRun, model.KindTalk:
			steps[n.Stream] = append(steps[n.Stream], n.Kind)
		}
	}
	want := map[string][]string{
		// The asking thread's one turn: what the review found, and how long
		// the turn took. No input is a person's: a review is sent none.
		storage.StreamMain: {model.KindTalk, model.KindRun, model.KindMessageAssistant, model.KindTurnDuration},
		// The review: each script, each command it ran, its answer.
		reviewThread: {model.KindTalk, model.KindRun, model.KindTool, model.KindTool, model.KindTool, model.KindTool,
			model.KindMessageAssistant, model.KindTurnDuration},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps by stream:\n%v\nwant\n%v", steps, want)
	}
	for _, n := range kindIn(d, model.KindTool) {
		if n.ID == "tool/exec-r1" || n.ID == "tool/exec-r2" {
			if n.Stream != reviewThread {
				t.Errorf("%s is a step of %q, want the review's thread", n.ID, n.Stream)
			}
		}
	}
}

// No record of the thread that asked names the review's thread, and no call
// started it. Its header says which thread it came from, so it is joined to
// the session and nothing is left open.
func TestAReviewAPersonAskedForIsJoined(t *testing.T) {
	d := landedReview(t)
	if len(d.Unresolved) != 0 {
		t.Fatalf("unresolved: %+v", d.Unresolved)
	}
	if len(d.Streams) != 2 {
		t.Fatalf("streams: %+v", d.Streams)
	}
	for _, rel := range d.Relations {
		if rel.Type == model.RelStarts {
			t.Errorf("a call is said to have started the review: %+v", rel)
		}
	}
}
