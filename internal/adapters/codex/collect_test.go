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
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/verify"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// thread is a thread's file being written, as Codex writes one: a header,
// then one record per line, each with the next ordinal.
type thread struct {
	t       *testing.T
	path    string
	ordinal int
}

func newThread(t *testing.T, root, rel string, m meta) *thread {
	t.Helper()
	writeFile(t, root, rel, headerLine(t, m)+"\n")
	return &thread{t: t, path: filepath.Join(root, filepath.FromSlash(rel)), ordinal: 1}
}

// line is one record of the given size, or of a small one when size is 0.
func (th *thread) line(size int) string {
	l := fmt.Sprintf(`{"timestamp":"2026-12-01T10:00:%02d.000Z","ordinal":%d,"type":"event_msg","payload":{"type":"note","text":"%s"}}`,
		th.ordinal%60, th.ordinal, strings.Repeat("x", size))
	th.ordinal++
	return l
}

func (th *thread) write(s string) {
	th.t.Helper()
	f, err := os.OpenFile(th.path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		th.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		th.t.Fatal(err)
	}
}

// add writes n whole records.
func (th *thread) add(n int) {
	th.t.Helper()
	for i := 0; i < n; i++ {
		th.write(th.line(0) + "\n")
	}
}

// collect runs one pass with a collector made for it, as a process started
// again would: nothing is carried from one pass to the next but the storage
// root.
func collect(t *testing.T, src string, zone *storage.Zone, maxDelta int64) *codex.Stats {
	t.Helper()
	st, err := codex.New(src, zone, maxDelta).CollectAll(nil)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func mustVerify(t *testing.T, zone *storage.Zone, session string, records int) {
	t.Helper()
	rep, err := verify.Session(zone, session)
	if err != nil || !rep.OK() || rep.Records != records {
		t.Fatalf("verify: %v, problems %d, records %d, want %d records and no problem", err, rep.Problems, rep.Records, records)
	}
}

func cursorOf(t *testing.T, zone *storage.Zone, session, stream, rel string) *storage.Cursor {
	t.Helper()
	cur, err := storage.LoadCursor(filepath.Join(zone.StreamDir(session, stream), "transcript.cursor"), storage.CursorAppend, rel)
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

func size(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return uint64(fi.Size())
}

// A pass lands the whole lines of a thread and stops before a line Codex has
// not finished. The next pass, in a process started again, goes on from the
// cursor the storage root holds: it lands what is new and nothing twice.
func TestCollectLandsWhatIsNewAfterARestart(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	rel := rollout("2026/12/01", rootID)
	th := newThread(t, src, rel, meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(3)
	whole := size(t, th.path)
	unfinished := th.line(0)
	th.write(unfinished[:20])

	st := collect(t, src, zone, 0)
	if !st.Complete() || st.Records != 4 || st.SourcesLanded != 1 || len(st.Changed) != 1 {
		t.Fatalf("first pass: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, "main", rel); cur.Offset != whole || cur.Ord != 4 || cur.State != storage.CursorActive {
		t.Fatalf("cursor after the first pass: offset %d ord %d state %s, want offset %d ord 4", cur.Offset, cur.Ord, cur.State, whole)
	}
	if got, _ := st.Outcomes.Of(rootID); got != storage.OutcomeIncomplete {
		t.Fatalf("a session with an unfinished line: outcome %q, want incomplete", got)
	}

	th.write(unfinished[20:] + "\n")
	th.add(1)
	if st := collect(t, src, zone, 0); !st.Complete() || st.Records != 2 {
		t.Fatalf("second pass: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, "main", rel); cur.Offset != size(t, th.path) || cur.Ord != 6 {
		t.Fatalf("cursor after the second pass: offset %d ord %d", cur.Offset, cur.Ord)
	}
	if st := collect(t, src, zone, 0); st.Records != 0 || len(st.Changed) != 0 {
		t.Fatalf("a pass with nothing new landed again: %+v", st)
	}
	mustVerify(t, zone, rootID, 6)
}

// A landed record keeps its line whole, and says where the line lay and when
// Codex wrote it. The file says which thread it came from.
func TestCollectKeepsEveryLineWhole(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	rel := rollout("2026/12/01", rootID)
	th := newThread(t, src, rel, meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(2)
	collect(t, src, zone, 0)

	files, err := storage.LandedFiles(zone, rootID)
	if err != nil || len(files) != 1 {
		t.Fatalf("landed files: %v %+v", err, files)
	}
	f, err := os.Open(files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hdr, recs, err := sessiondata.All(f)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.Adapter != "codex-local/0.1.0" || hdr.Dialect != "codex/1" || hdr.Kind != sessiondata.KindTranscript ||
		hdr.Src != rel || hdr.Session != rootID || hdr.Stream != "main" {
		t.Fatalf("header = %+v", hdr)
	}
	source, err := os.ReadFile(th.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(source), "\n"), "\n")
	if len(recs) != len(lines) {
		t.Fatalf("%d records for %d lines", len(recs), len(lines))
	}
	var off uint64
	for i, rec := range recs {
		if i == 0 {
			// The header is a record the dialect describes: it holds the
			// header's own JSON, as the source wrote it.
			if d := string(rec.Parts[0].Data); d == "" || !strings.Contains(lines[0], d) {
				t.Fatalf("the header record does not hold the header: %s", d)
			}
		} else if raw, err := rec.Parts[0].Raw(); err != nil || string(raw) != lines[i] {
			t.Fatalf("record %d does not hold its line: %v", i+1, err)
		}
		if rec.Ord != uint64(i+1) || rec.Off != off || rec.Bytes != len(lines[i]) || rec.Time == "" {
			t.Fatalf("record %d: ord %d off %d bytes %d time %q", i+1, rec.Ord, rec.Off, rec.Bytes, rec.Time)
		}
		off += uint64(len(lines[i]) + 1)
	}
}

// A thread another thread started lands in the session of the thread a person
// started, as a stream of its own.
func TestCollectLandsAChildThreadInItsSession(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	newThread(t, src, rollout("2026/12/02", childID), meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/helper"}).add(2)

	st := collect(t, src, zone, 0)
	if !st.Complete() || st.Sessions != 1 || st.SourcesLanded != 2 || st.Records != 5 {
		t.Fatalf("pass: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, childID, rollout("2026/12/02", childID)); cur.Ord != 3 {
		t.Fatalf("the child's cursor: ord %d, want 3", cur.Ord)
	}
	mustVerify(t, zone, rootID, 5)
}

// A thread that names the thread it came from and is no agent's is one no
// call started: a review a person asked for, or one Codex ran by itself. No
// record of the thread it came from names it, so what its header says
// started it lands once, beside its lines. A thread a call started is named
// by the notice of that call, and gets none.
func TestCollectLandsWhatStartedAThreadNoCallStarted(t *testing.T) {
	for name, c := range map[string]struct {
		m    meta
		said bool
	}{
		"a review a person asked for": {meta{Origin: "subagent"}, true},
		"a review Codex ran itself":   {meta{Origin: "guardian_review"}, true},
		"a thread a call started":     {meta{Origin: "subagent", Agent: "/root/helper"}, false},
	} {
		src, zone := t.TempDir(), storage.NewZone(t.TempDir())
		newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
		c.m.ID, c.m.SessionID, c.m.Parent = childID, rootID, rootID
		newThread(t, src, rollout("2026/12/01", childID), c.m).add(1)

		st := collect(t, src, zone, 0)
		want := 4
		if c.said {
			want = 5
		}
		if !st.Complete() || st.Records != want {
			t.Fatalf("%s: %d records, want %d: %+v", name, st.Records, want, st)
		}
		files, err := storage.LandedFiles(zone, rootID)
		if err != nil {
			t.Fatal(err)
		}
		said := 0
		for _, f := range files {
			if f.Stream == childID && strings.HasPrefix(filepath.Base(f.Path), "meta-") {
				said++
			}
		}
		if (said == 1) != c.said {
			t.Errorf("%s: %d files say what started the thread", name, said)
		}
		// A second pass lands it no second time.
		if st := collect(t, src, zone, 0); st.Records != 0 {
			t.Errorf("%s: a second pass landed %d records", name, st.Records)
		}
	}
}

// A file whose header Codex has not finished writing names no session yet.
// It can be a new thread of any session, so the pass does not say that any
// session was read to its end.
func TestCollectIsNotCompleteBesideAFileStillStarting(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	if st := collect(t, src, zone, 0); st.Outcomes.Unattributed {
		t.Fatalf("a pass over whole files: %+v", st.Outcomes)
	}
	writeFile(t, src, rollout("2026/12/01", childID), `{"type":"session_meta","payload":{"id":"`)
	st := collect(t, src, zone, 0)
	if !st.Outcomes.Unattributed || st.Skipped.Starting != 1 || st.Skipped.Total() != 0 || len(st.Errors) != 0 {
		t.Fatalf("outcomes %+v, skipped %+v, errors %v", st.Outcomes, st.Skipped, st.Errors)
	}
	if o, _ := st.Outcomes.Of(rootID); o != storage.OutcomeUnknown {
		t.Fatalf("the session's outcome is %q, want unknown", o)
	}
}

// A Codex stopped as it made a thread's file leaves the file empty or its
// header cut short, for good. Waited for without end, one such file kept
// every session from being known as complete. It is waited for while it is
// new, then counted, and the sessions beside it are complete again. A header
// finished after all is read, so nothing is lost by giving up.
func TestCollectGivesUpOnAHeaderNeverFinished(t *testing.T) {
	whole := headerLine(t, meta{ID: childID, SessionID: rootID, Origin: "subagent", Parent: rootID}) + "\n"
	for name, head := range map[string]string{"empty": "", "cut short": whole[:40], "all but its line end": whole[:len(whole)-1]} {
		src, zone := t.TempDir(), storage.NewZone(t.TempDir())
		newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
		rel := rollout("2026/12/01", childID)
		for _, c := range []struct {
			age                  time.Duration
			starting, unreadable int
			outcome              storage.Outcome
		}{
			{0, 1, 0, storage.OutcomeUnknown},
			{9 * time.Minute, 1, 0, storage.OutcomeUnknown},
			{11 * time.Minute, 0, 1, storage.OutcomeComplete},
			{30 * 24 * time.Hour, 0, 1, storage.OutcomeComplete},
		} {
			writeFile(t, src, rel, head)
			at := time.Now().Add(-c.age)
			if err := os.Chtimes(filepath.Join(src, filepath.FromSlash(rel)), at, at); err != nil {
				t.Fatal(err)
			}
			st := collect(t, src, zone, 0)
			if o, _ := st.Outcomes.Of(rootID); o != c.outcome || st.Skipped.Starting != c.starting ||
				st.Skipped.Unreadable != c.unreadable || st.Skipped.Total() != c.unreadable {
				t.Errorf("%s, written %v ago: outcome %q, skipped %+v", name, c.age, o, st.Skipped)
			}
		}
		// Finished after it was given up on, and still old: it is read.
		writeFile(t, src, rel, whole)
		at := time.Now().Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(src, filepath.FromSlash(rel)), at, at); err != nil {
			t.Fatal(err)
		}
		if st := collect(t, src, zone, 0); st.SourcesLanded != 1 || st.Skipped.Total() != 0 || st.Outcomes.Unattributed {
			t.Errorf("%s, finished later: landed %d, skipped %+v", name, st.SourcesLanded, st.Skipped)
		}
	}
}

// Codex compresses a thread it has not written for seven days and removes the
// plain file, and writes the plain file back when the thread is taken up
// again. The file put back is another file with the same bytes. The pass
// checks those bytes and goes on from the cursor, landing only what is new.
func TestCollectGoesOnWhenCodexPutsAFileBack(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	rel := rollout("2026/12/01", rootID)
	th := newThread(t, src, rel, meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(3)
	collect(t, src, zone, 0)
	before := cursorOf(t, zone, rootID, "main", rel)

	// Compressed: the plain file is gone, and discovery counts the other.
	if err := os.Rename(th.path, th.path+".zst"); err != nil {
		t.Fatal(err)
	}
	st := collect(t, src, zone, 0)
	if !st.Complete() || st.Sessions != 0 || st.Skipped.Compressed != 1 {
		t.Fatalf("pass over a compressed thread: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, "main", rel); cur.Offset != before.Offset || cur.State != storage.CursorActive {
		t.Fatalf("the cursor moved while the thread was compressed: %+v", cur)
	}

	// Put back: a new file while the old one still exists, so it cannot be
	// given the same identity.
	old, err := os.ReadFile(th.path + ".zst")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(th.path, old, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(th.path + ".zst"); err != nil {
		t.Fatal(err)
	}
	th.add(2)
	if st := collect(t, src, zone, 0); !st.Complete() || st.Records != 2 {
		t.Fatalf("pass after the thread was put back: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, "main", rel); cur.Ino == before.Ino || cur.Ord != 6 {
		t.Fatalf("cursor after the thread was put back: ino %d (was %d) ord %d", cur.Ino, before.Ino, cur.Ord)
	}
	mustVerify(t, zone, rootID, 6)
}

// A file whose bytes before the cursor changed is not the file that was
// read. The pass stops at it rather than go on from a position that no longer
// means what it did, and it stays stopped until a person looks.
func TestCollectStopsAtARewrittenFile(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	rel := rollout("2026/12/01", rootID)
	th := newThread(t, src, rel, meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(3)
	collect(t, src, zone, 0)

	writeFile(t, src, rel, headerLine(t, meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/another"})+"\n")
	th.ordinal = 1
	th.add(6)
	st := collect(t, src, zone, 0)
	if st.Complete() || st.Conflicts != 1 || st.Records != 0 || len(st.Errors) != 1 {
		t.Fatalf("pass over a rewritten file: %+v", st)
	}
	if cur := cursorOf(t, zone, rootID, "main", rel); cur.State != storage.CursorConflict {
		t.Fatalf("cursor state = %s", cur.State)
	}
	if st := collect(t, src, zone, 0); st.Conflicts != 1 || st.Records != 0 {
		t.Fatalf("the next pass read past the conflict: %+v", st)
	}
	mustVerify(t, zone, rootID, 4)
}

// A landed file fits the budget, so a long thread lands as several files in
// one pass. A single line over the budget lands alone, with what does not fit
// taken out, and the lines after it still land.
func TestCollectCutsAtTheBudget(t *testing.T) {
	const budget = 8 << 10
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	th := newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(40)
	th.write(th.line(4*budget) + "\n")
	th.add(40)

	st := collect(t, src, zone, budget)
	if !st.Complete() || st.Records != 82 {
		t.Fatalf("pass: %+v", st)
	}
	files, err := storage.LandedFiles(zone, rootID)
	if err != nil || len(files) < 3 {
		t.Fatalf("landed files: %v, %d", err, len(files))
	}
	for _, lf := range files {
		if n := size(t, lf.Path); n > budget {
			t.Fatalf("%s is %d bytes, over the budget of %d", filepath.Base(lf.Path), n, budget)
		}
	}
	mustVerify(t, zone, rootID, 82)
}

// A session's name lands once, and again when a person renames the thread.
// The latest one landed is the record that carries the title.
func TestCollectLandsANameWhenItChanges(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	name := func(n string) string {
		return `{"id":"` + rootID + `","thread_name":"` + n + `","updated_at":"2026-12-01T10:00:00Z"}` + "\n"
	}

	// No index yet: the thread lands, and no name.
	if st := collect(t, src, zone, 0); st.Records != 2 {
		t.Fatalf("with no index: %+v", st)
	}
	writeFile(t, src, "session_index.jsonl", name("first name"))
	if st := collect(t, src, zone, 0); st.Records != 1 || len(st.Changed) != 1 {
		t.Fatalf("the name: %+v", st)
	}
	if st := collect(t, src, zone, 0); st.Records != 0 || len(st.Changed) != 0 {
		t.Fatalf("the same name landed again: %+v", st)
	}
	writeFile(t, src, "session_index.jsonl", name("first name")+name("second name"))
	if st := collect(t, src, zone, 0); st.Records != 1 {
		t.Fatalf("the new name: %+v", st)
	}
	mustVerify(t, zone, rootID, 4)

	names, sources := landedNames(t, zone, rootID)
	if !reflect.DeepEqual(names, []string{"first name", "second name"}) ||
		!reflect.DeepEqual(sources, []string{"session_index.jsonl", "session_index.jsonl"}) {
		t.Fatalf("names landed: %v from %v", names, sources)
	}
}

// landedNames gives the names landed for a session in the order they landed,
// and the source each was read from.
func landedNames(t *testing.T, zone *storage.Zone, session string) (names, sources []string) {
	t.Helper()
	files, err := storage.LandedFiles(zone, session)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasPrefix(filepath.Base(f.Path), "meta-") {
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
		if r.Header().Kind != sessiondata.KindAgentMeta || r.Header().Stream != storage.StreamMain {
			t.Fatalf("the name's file: %+v", r.Header())
		}
		rec, err := r.Next()
		in.Close()
		if err != nil || rec.ID != "" {
			t.Fatalf("the name's record: %+v %v", rec, err)
		}
		names, sources = append(names, rec.Label), append(sources, r.Header().Src)
	}
	return names, sources
}

// input is the line the interface shows for what a person typed, with the
// given content.
func input(content string) string {
	return shown(`{"type":"UserMessage","id":"item-1","content":[`+content+`]}`) + "\n"
}

// Codex names a thread some time after it starts, and some never. Until its
// index names a session, the first line of what the person first typed does,
// as in Codex's own list.
func TestCollectNamesASessionByItsFirstInput(t *testing.T) {
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	rel := rollout("2026/12/01", rootID)
	th := newThread(t, src, rel, meta{ID: rootID, SessionID: rootID, Origin: "user"})
	th.add(2)

	// Nothing typed yet: the thread lands, and no name.
	if st := collect(t, src, zone, 0); st.Records != 3 {
		t.Fatalf("with nothing typed: %+v", st)
	}
	// A line with no end is still being written.
	whole := input(`{"type":"text","text":"\n  fix the mean  \nand say what was wrong"},{"type":"local_image","path":"/made/up/shot.png"}`)
	th.write(whole[:len(whole)-1])
	if st := collect(t, src, zone, 0); st.Records != 0 {
		t.Fatalf("with half a line: %+v", st)
	}
	th.write("\n")
	th.write(input(`{"type":"text","text":"something typed later"}`))
	if st := collect(t, src, zone, 0); st.Records != 3 {
		t.Fatalf("the input and its name: %+v", st)
	}
	// The name is looked for once.
	th.add(1)
	if st := collect(t, src, zone, 0); st.Records != 1 {
		t.Fatalf("the name landed again: %+v", st)
	}
	// The name Codex gives later takes its place.
	writeFile(t, src, "session_index.jsonl", `{"id":"`+rootID+`","thread_name":"given name","updated_at":"2026-12-01T10:00:00Z"}`+"\n")
	if st := collect(t, src, zone, 0); st.Records != 1 {
		t.Fatalf("the given name: %+v", st)
	}
	mustVerify(t, zone, rootID, 8)

	names, sources := landedNames(t, zone, rootID)
	if !reflect.DeepEqual(names, []string{"fix the mean", "given name"}) ||
		!reflect.DeepEqual(sources, []string{rel, "session_index.jsonl"}) {
		t.Fatalf("names landed: %v from %v", names, sources)
	}
}

// A name taken from what a person typed is one line of at most 60 whole
// characters. An input with no text, and what was sent to a thread that
// another thread started, name nothing.
func TestCollectCutsANameTakenFromAnInput(t *testing.T) {
	long := strings.Repeat("\u6d4b\u8bd5", 40)
	for _, c := range []struct {
		what, content string
		origin        string
		names         []string
	}{
		{"a long line", `{"type":"text","text":"` + long + `"}`, "user", []string{strings.Repeat("\u6d4b\u8bd5", 30)}},
		{"a cut that ends in a space", `{"type":"text","text":"` + strings.Repeat("a", 59) + ` b c"}`, "user", []string{strings.Repeat("a", 59)}},
		{"text in two pieces", `{"type":"text","text":"one "},{"type":"text","text":"line\r\nmore"}`, "user", []string{"one line"}},
		{"no text", `{"type":"local_image","path":"/made/up/shot.png"}`, "user", nil},
		{"only space", `{"type":"text","text":" \n "}`, "user", nil},
	} {
		src, zone := t.TempDir(), storage.NewZone(t.TempDir())
		newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: c.origin}).write(input(c.content))
		collect(t, src, zone, 0)
		if names, _ := landedNames(t, zone, rootID); !reflect.DeepEqual(names, c.names) {
			t.Errorf("%s: names landed: %q", c.what, names)
		}
	}

	// A child thread's file holds such an item too. Only the first thread's
	// names the session.
	src, zone := t.TempDir(), storage.NewZone(t.TempDir())
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	newThread(t, src, rollout("2026/12/01", childID), meta{ID: childID, SessionID: rootID, Parent: rootID, Origin: "subagent", Agent: "/root/helper"}).
		write(input(`{"type":"text","text":"a task for the child"}`))
	collect(t, src, zone, 0)
	if names, _ := landedNames(t, zone, rootID); names != nil {
		t.Errorf("a child's input named the session: %q", names)
	}
}
