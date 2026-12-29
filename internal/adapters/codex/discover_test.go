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
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
)

// The ids are made up. They have the shape Codex gives a thread.
const (
	rootID    = "01a00000-0000-7000-8000-000000000001"
	childID   = "01a00000-0000-7000-8000-000000000002"
	nestedID  = "01a00000-0000-7000-8000-000000000003"
	orphanID  = "01a00000-0000-7000-8000-000000000004"
	goneRoot  = "01a00000-0000-7000-8000-000000000005"
	otherID   = "01a00000-0000-7000-8000-000000000006"
	stamp     = "2026-12-01T10-00-00"
	headerEnd = "\n{\"type\":\"turn_context\",\"payload\":{}}\n"
)

// meta is a thread's header, written as Codex writes it.
type meta struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id,omitempty"`
	Parent    string `json:"parent_thread_id,omitempty"`
	Origin    string `json:"thread_source,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Agent     string `json:"agent_path,omitempty"`
	OwnFrom   any    `json:"subagent_history_start_ordinal,omitempty"`
	Version   string `json:"cli_version,omitempty"`
	Prompt    string `json:"base_instructions,omitempty"`
}

func headerLine(t *testing.T, m meta) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"timestamp": "2026-12-01T10:00:00.000Z", "ordinal": 0, "type": "session_meta", "payload": m})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rollout(day, id string) string {
	return "sessions/" + day + "/rollout-" + stamp + "-" + id + ".jsonl"
}

func discover(t *testing.T, root string) ([]codex.Session, codex.Skipped, []error) {
	t.Helper()
	sessions, skipped, warnings, err := codex.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	return sessions, skipped, warnings
}

// A session is every thread whose header names it, wherever the file lies.
// The thread a person started is the main stream and comes first. A thread
// two levels below it names the same session, not its own parent.
func TestDiscoverGroupsThreadsBySession(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID),
		headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/work/project"})+headerEnd)
	writeFile(t, root, rollout("2026/12/02", nestedID),
		headerLine(t, meta{ID: nestedID, SessionID: rootID, Parent: childID, Origin: "guardian_review", Cwd: "/elsewhere"})+headerEnd)
	writeFile(t, root, rollout("2026/12/01", childID),
		headerLine(t, meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Cwd: "/elsewhere"})+headerEnd)

	sessions, skipped, warnings := discover(t, root)
	if len(warnings) != 0 || skipped.Total() != 0 {
		t.Fatalf("warnings %v, skipped %+v", warnings, skipped)
	}
	want := []codex.Session{{ID: rootID, Cwd: "/work/project", Sources: []codex.Source{
		{Path: filepath.Join(root, filepath.FromSlash(rollout("2026/12/01", rootID))), Rel: rollout("2026/12/01", rootID),
			Session: rootID, Stream: "main", Thread: rootID, Origin: "user"},
		{Path: filepath.Join(root, filepath.FromSlash(rollout("2026/12/01", childID))), Rel: rollout("2026/12/01", childID),
			Session: rootID, Stream: childID, Thread: childID, Parent: rootID, Origin: "subagent"},
		{Path: filepath.Join(root, filepath.FromSlash(rollout("2026/12/02", nestedID))), Rel: rollout("2026/12/02", nestedID),
			Session: rootID, Stream: nestedID, Thread: nestedID, Parent: childID, Origin: "guardian_review"},
	}}}
	if !reflect.DeepEqual(sessions, want) {
		t.Fatalf("sessions =\n%+v\nwant\n%+v", sessions, want)
	}
}

// A thread a call started begins with copies of the starting thread's
// records, and its header says where its own begin. The place is relied on
// from Codex 0.180: an earlier one gave a place past the file's end for
// threads that held a turn of their own.
func TestDiscoverReadsWhereAThreadsOwnRecordsBegin(t *testing.T) {
	cases := map[string]struct {
		version string
		place   any
		want    uint64
	}{
		"01a00000-0000-7000-8000-0000000000d1": {"0.180.0", 17, 17},
		"01a00000-0000-7000-8000-0000000000d2": {"0.181.0-alpha.2", 23, 23},
		"01a00000-0000-7000-8000-0000000000d3": {"1.0.0", 9, 9},
		// An earlier version, and a version that can not be read.
		"01a00000-0000-7000-8000-0000000000d4": {"0.174.0-alpha.17", 17, 0},
		"01a00000-0000-7000-8000-0000000000d5": {"0.179.9", 17, 0},
		"01a00000-0000-7000-8000-0000000000d6": {"", 17, 0},
		"01a00000-0000-7000-8000-0000000000d7": {"next", 17, 0},
		// A value that is no count is read as none. The thread is still found.
		"01a00000-0000-7000-8000-0000000000d8": {"0.180.0", "soon", 0},
		"01a00000-0000-7000-8000-0000000000d9": {"0.180.0", -3, 0},
		"01a00000-0000-7000-8000-0000000000da": {"0.180.0", nil, 0},
	}
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID),
		headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/work/project"})+headerEnd)
	for id, c := range cases {
		writeFile(t, root, rollout("2026/12/01", id), headerLine(t,
			meta{ID: id, SessionID: rootID, Parent: rootID, Origin: "subagent", OwnFrom: c.place, Version: c.version})+headerEnd)
	}

	sessions, _, _ := discover(t, root)
	if len(sessions) != 1 || len(sessions[0].Sources) != len(cases)+1 {
		t.Fatalf("%d sessions: %+v", len(sessions), sessions)
	}
	for _, src := range sessions[0].Sources {
		if c, ok := cases[src.Thread]; ok && src.OwnFrom != c.want {
			t.Errorf("version %q, place %v: own records begin at %d, want %d", c.version, c.place, src.OwnFrom, c.want)
		}
	}
}

func TestDiscoverNamesTheThreadsAThreadStarted(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID),
		headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/work/project"})+headerEnd)
	writeFile(t, root, rollout("2026/12/01", childID),
		headerLine(t, meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/count"})+headerEnd)
	writeFile(t, root, rollout("2026/12/01", otherID),
		headerLine(t, meta{ID: otherID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/words"})+headerEnd)
	// A thread the first agent started, and a review, which is no agent.
	writeFile(t, root, rollout("2026/12/02", nestedID),
		headerLine(t, meta{ID: nestedID, SessionID: rootID, Parent: childID, Origin: "subagent", Agent: "/root/count/lines"})+headerEnd)
	writeFile(t, root, rollout("2026/12/02", orphanID),
		headerLine(t, meta{ID: orphanID, SessionID: rootID, Parent: rootID, Origin: "guardian_review"})+headerEnd)

	started := func() map[string]map[string]string {
		sessions, _, _ := discover(t, root)
		if len(sessions) != 1 {
			t.Fatalf("%d sessions", len(sessions))
		}
		out := map[string]map[string]string{}
		for _, src := range sessions[0].Sources {
			out[src.Thread] = src.Started
		}
		return out
	}
	want := map[string]map[string]string{
		rootID:   {"/root/count": childID, "/root/words": otherID},
		childID:  {"/root/count/lines": nestedID},
		otherID:  nil,
		nestedID: nil,
		orphanID: nil,
	}
	if got := started(); !reflect.DeepEqual(got, want) {
		t.Fatalf("started = %v, want %v", got, want)
	}

	// Codex refuses a path that is taken. Were two headers to hold one path
	// all the same, a note with that path would name neither thread.
	writeFile(t, root, rollout("2026/12/03", goneRoot),
		headerLine(t, meta{ID: goneRoot, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/words"})+headerEnd)
	want[rootID] = map[string]string{"/root/count": childID}
	want[goneRoot] = nil
	if got := started(); !reflect.DeepEqual(got, want) {
		t.Fatalf("with a shared path, started = %v, want %v", got, want)
	}
}

// A person can archive the thread they started while the threads it started
// stay behind. What is left has no prompt and no answer, so the session is
// not collected, and its files are counted.
func TestDiscoverLeavesASessionWithoutItsFirstThread(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", orphanID),
		headerLine(t, meta{ID: orphanID, SessionID: goneRoot, Parent: goneRoot, Origin: "guardian_review", Cwd: "/work/project"})+headerEnd)
	writeFile(t, root, "archived_sessions/rollout-"+stamp+"-"+goneRoot+".jsonl",
		headerLine(t, meta{ID: goneRoot, SessionID: goneRoot, Origin: "user", Cwd: "/work/project"})+headerEnd)
	writeFile(t, root, rollout("2026/12/02", nestedID),
		headerLine(t, meta{ID: nestedID, SessionID: goneRoot, Parent: orphanID, Origin: "subagent", Cwd: "/work/project"})+headerEnd)
	// A session whose first thread is there is found as ever.
	writeFile(t, root, rollout("2026/12/01", rootID),
		headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/work/project"})+headerEnd)

	sessions, skipped, _ := discover(t, root)
	if len(sessions) != 1 || sessions[0].ID != rootID {
		t.Fatalf("sessions = %+v", sessions)
	}
	if skipped != (codex.Skipped{Archived: 1, WithoutFirst: 2}) {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// What is not collected is counted, so a person is told it is there. What is
// not a thread's file at all is passed over without a count.
func TestDiscoverCountsWhatItLeaves(t *testing.T) {
	root := t.TempDir()
	day := "2026/12/01"
	name := func(id string) string { return "rollout-" + stamp + "-" + id + ".jsonl" }

	// Compressed and archived threads, in both forms.
	writeFile(t, root, rollout(day, rootID)+".zst", "not read")
	writeFile(t, root, "archived_sessions/"+name(childID), "not read")
	writeFile(t, root, "archived_sessions/"+name(nestedID)+".zst", "not read")

	// Headers this adapter cannot place in a session.
	writeFile(t, root, "sessions/2026/12/02/"+name(rootID), "not json\n")
	writeFile(t, root, "sessions/2026/12/03/"+name(rootID), `{"type":"turn_context","payload":{}}`+"\n")
	writeFile(t, root, "sessions/2026/12/04/"+name(rootID),
		headerLine(t, meta{ID: otherID, SessionID: otherID})+"\n")
	writeFile(t, root, "sessions/2026/12/05/"+name(rootID), headerLine(t, meta{ID: rootID})+"\n")

	// Not counted: a header Codex has not finished writing, an empty file,
	// another file in a day directory, and a thread's file at another depth.
	writeFile(t, root, "sessions/2026/12/06/"+name(rootID), headerLine(t, meta{ID: rootID, SessionID: rootID}))
	writeFile(t, root, "sessions/2026/12/07/"+name(rootID), "")
	writeFile(t, root, "sessions/"+day+"/notes.jsonl", "{}\n")
	writeFile(t, root, "sessions/2026/"+name(childID), headerLine(t, meta{ID: childID, SessionID: childID})+"\n")

	sessions, skipped, warnings := discover(t, root)
	if len(sessions) != 0 || len(warnings) != 0 {
		t.Fatalf("sessions %+v, warnings %v", sessions, warnings)
	}
	want := codex.Skipped{Compressed: 1, Archived: 2, Unreadable: 4}
	if skipped != want || skipped.Total() != 7 {
		t.Fatalf("skipped = %+v, want %+v", skipped, want)
	}
}

// A header carries the system prompt and reaches 48 KB in measured files. A
// reader that stopped at 64 KB would drop a longer one without saying so.
func TestDiscoverReadsALongHeader(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID),
		headerLine(t, meta{ID: rootID, SessionID: rootID, Prompt: strings.Repeat("x", 200_000)})+headerEnd)
	sessions, skipped, _ := discover(t, root)
	if len(sessions) != 1 || skipped.Total() != 0 {
		t.Fatalf("sessions %+v, skipped %+v", sessions, skipped)
	}
}

// A header's session becomes a directory of the storage root. One that is no
// id could name a path outside it, so its file is counted and left alone.
func TestDiscoverRefusesASessionThatIsNoID(t *testing.T) {
	for _, session := range []string{"../../outside", "/abs/path", "a/b", "..", "not-an-id", rootID + "/x"} {
		root := t.TempDir()
		writeFile(t, root, rollout("2026/12/01", rootID),
			headerLine(t, meta{ID: rootID, SessionID: session, Origin: "user"})+headerEnd)
		sessions, skipped, _ := discover(t, root)
		if len(sessions) != 0 || skipped.Unreadable != 1 {
			t.Errorf("session %q: sessions=%+v skipped=%+v", session, sessions, skipped)
		}
	}
}

// A file that is plainly a thread's and is not named the way this adapter
// reads is counted, as a later Codex names the file of a thread a person took
// back. A header with no end within the bound is counted too: waiting does
// not help it. Neither is passed over in silence. A file that is not a
// thread's is not counted.
func TestDiscoverCountsAFileItCannotPlace(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "sessions/2026/12/01/rollout-"+stamp+"-"+rootID+"_"+childID+".jsonl",
		headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user"})+headerEnd)
	writeFile(t, root, "sessions/2026/12/01/notes.txt", "not a thread")
	writeFile(t, root, rollout("2026/12/02", childID), strings.Repeat("x", 1<<20+1))
	// A first line Codex is still writing is not counted.
	writeFile(t, root, rollout("2026/12/03", nestedID), `{"type":"session_meta","payload":{"id":"`)

	sessions, skipped, warnings := discover(t, root)
	if len(sessions) != 0 || len(warnings) != 0 {
		t.Fatalf("sessions=%+v warnings=%v", sessions, warnings)
	}
	if skipped.Misnamed != 1 || skipped.Unreadable != 1 || skipped.Total() != 2 {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// A session is named by Codex's index, which holds a line for each naming.
// The last line that names the thread a person started is the session's name.
// A line with no name, a line that does not read, and the name of another
// thread name nothing.
func TestDiscoverNamesASessionByTheIndex(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID), headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user"})+headerEnd)
	writeFile(t, root, rollout("2026/12/01", childID), headerLine(t, meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent"})+headerEnd)
	writeFile(t, root, rollout("2026/12/01", otherID), headerLine(t, meta{ID: otherID, SessionID: otherID, Origin: "user"})+headerEnd)
	latest := `{"id":"` + rootID + `","thread_name":"second name","updated_at":"2026-12-01T10:05:00Z"}`
	writeFile(t, root, "session_index.jsonl", strings.Join([]string{
		`{"id":"` + rootID + `","thread_name":"first name","updated_at":"2026-12-01T10:00:00Z"}`,
		`{"id":"` + childID + `","thread_name":"a child's name","updated_at":"2026-12-01T10:01:00Z"}`,
		latest,
		`{"id":"` + rootID + `","thread_name":"","updated_at":"2026-12-01T10:06:00Z"}`,
		`{"id":"` + goneRoot + `","thread_name":"an archived thread","updated_at":"2026-12-01T10:07:00Z"}`,
		`not a line of the index`,
		``,
	}, "\n"))

	sessions, _, warnings := discover(t, root)
	if len(warnings) != 0 || len(sessions) != 2 {
		t.Fatalf("sessions=%d warnings=%v", len(sessions), warnings)
	}
	got := map[string]string{}
	for _, s := range sessions {
		got[s.ID] = string(s.Name)
	}
	if want := map[string]string{rootID: latest, otherID: ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

// A machine where Codex never ran has no sessions directory. That is no
// session, and no error.
func TestDiscoverWithoutASessionsDirectory(t *testing.T) {
	sessions, skipped, warnings := discover(t, t.TempDir())
	if len(sessions) != 0 || skipped.Total() != 0 || len(warnings) != 0 {
		t.Fatalf("sessions %+v, skipped %+v, warnings %v", sessions, skipped, warnings)
	}
}

// A directory that cannot be read hides files. The pass reports it, and still
// returns the sessions it could read.
func TestDiscoverReportsAnUnreadableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test cannot read")
	}
	root := t.TempDir()
	writeFile(t, root, rollout("2026/12/01", rootID), headerLine(t, meta{ID: rootID, SessionID: rootID})+headerEnd)
	writeFile(t, root, rollout("2026/12/02", childID), headerLine(t, meta{ID: childID, SessionID: childID})+headerEnd)
	hidden := filepath.Join(root, "sessions", "2026", "12", "02")
	if err := os.Chmod(hidden, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hidden, 0o755) })

	sessions, _, warnings := discover(t, root)
	if len(sessions) != 1 || sessions[0].ID != rootID {
		t.Fatalf("sessions = %+v", sessions)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0].Error(), hidden) {
		t.Fatalf("warnings = %v", warnings)
	}
}
