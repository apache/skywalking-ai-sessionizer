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
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
)

const (
	// sessionsDir holds the threads Codex is still writing or may write
	// again, as sessions/<year>/<month>/<day>/<file>.
	sessionsDir = "sessions"
	// archivedDir holds the threads a person archived. Codex moves a thread's
	// file there, and keeps them in one flat directory.
	archivedDir = "archived_sessions"
	// compressedSuffix is what Codex adds to a file it compressed. It
	// compresses a file that was not written for seven days, and removes the
	// plain one.
	compressedSuffix = ".zst"
	// headerType is the type of a file's first record, which describes the
	// thread.
	headerType = "session_meta"
	// indexFile is where Codex keeps the names of its threads, in its home.
	// A thread's own file holds no name.
	indexFile = "session_index.jsonl"
	// maxIndexBytes bounds the read of the index. The measured one held 570
	// names in 73 KB.
	maxIndexBytes = 64 << 20
	// maxHeaderBytes bounds the read of a file's first line. The largest of
	// 754 measured headers was 48,746 bytes: a header carries the system
	// prompt.
	maxHeaderBytes = 1 << 20
	// headerSettle is how long a file whose header has no end is left alone
	// before it is called unreadable. Codex writes the header when it makes
	// the file, so a pass can meet it half written, and only for a moment.
	// A Codex that was stopped then leaves it so for good: 4 of 40 stopped
	// as they made the file left an empty one or a header cut short, and no
	// later run repaired it. That was measured in the review of this
	// adapter and not on this machine. A file given up on too early costs
	// little, since every pass reads its header again.
	headerSettle = 10 * time.Minute
)

// threadID is the shape of a thread's id, and so of a session's, which is the
// id of its first thread.
const threadID = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

// rolloutRe matches the name Codex gives a thread's file, and takes the
// thread's id from it. All 754 measured files are named so.
var rolloutRe = regexp.MustCompile(`^rollout-\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-(` + threadID + `)\.jsonl$`)

// sessionIDRe matches a session's id. A header's session becomes a directory
// of the storage root, so one of any other shape is not taken: it could name
// a path outside the root. All 754 measured headers name one of this shape.
var sessionIDRe = regexp.MustCompile(`^` + threadID + `$`)

// rolloutPrefix and rolloutSuffix are how every file of a thread is named,
// whatever lies between them.
const (
	rolloutPrefix = "rollout-"
	rolloutSuffix = ".jsonl"
)

// Source is one thread's file.
type Source struct {
	// Path is absolute. Rel is relative to the source root, with forward
	// slashes on every platform.
	Path, Rel string
	Session   string
	// Stream is "main" for the thread a person started, and the thread's own
	// id for every other thread of the session.
	Stream string
	// Thread is the thread's id.
	Thread string
	// Parent is the thread that started this one. It is empty for the thread
	// a person started.
	Parent string
	// Origin is what the header says started the thread, its thread_source:
	// a person, a subagent call, or a review Codex ran on its own.
	Origin string
	// Agent is the path Codex gave the agent that runs in the thread, as its
	// header says it. It is empty for a thread that is no agent's.
	Agent string
	// Started names the threads this one started, by their agent's path. A
	// note one agent sent another names its author by path alone, so this is
	// what says which thread a note came from. Discovery leaves it empty: the
	// thread's own file says it, and it is read with each window of the
	// file. See startedThreads.
	Started map[string]string
	// OwnFrom is where the thread's own records begin: the place, counted
	// from 0, of the first line Codex did not copy from the thread that
	// started this one. It is 0 for a thread whose header names no such
	// place. No line of such a thread is taken for a copy.
	OwnFrom uint64
}

// copied reports whether a line is one Codex copied from the thread that
// started this one. ord is the line's place counted from 1, as a record's
// Ord holds it.
//
// Codex 0.180 begins the file of a thread a call started with the history
// of the thread that made the call: its header, its messages, its calls and
// their results, and its turn, which the copy ends as aborted. The thread's
// header says where its own records begin, as
// subagent_history_start_ordinal. Measured on 6 such threads in 3 sessions:
// 113 lines lay before that place and after the header. 79 of them name a
// turn, and each names a turn of the starting thread. 120 lines lay at that
// place or after, and none names such a turn.
//
// The file's first line is never a copy. It is the thread's own header.
func (s Source) copied(ord uint64) bool {
	return ord > 1 && ord <= s.OwnFrom
}

// byPerson reports whether a person started the thread.
//
// A header says what started its thread as thread_source. A header that
// says nothing, and names no thread that started this one, is read as a
// person's too: a client that works through Codex's app server can write
// such a header, and what a person typed in its thread was read as no
// one's. Every thread Codex starts by itself names the thread it came from,
// in all 12 measured of Codex 0.180, so no such thread is taken for a
// person's by this rule.
//
// No header of Codex 0.180 without a thread_source was measured: all 24
// name one. The shape was reported for Codex 0.172 to 0.177.
func (s Source) byPerson() bool {
	return s.Origin == originPerson || (s.Origin == "" && s.Parent == "")
}

// streamOf is the stream a thread of a session lands in: "main" for the
// thread a person started, whose id is the session's, and the thread's own id
// for any other.
func streamOf(session, thread string) string {
	if thread == session {
		return storage.StreamMain
	}
	return thread
}

// Session is one Codex session: the thread a person started, and every
// thread started under it.
type Session struct {
	ID string
	// Cwd is the working directory of the thread a person started. It is what
	// the include and exclude patterns are matched against.
	Cwd string
	// Name is the line of Codex's index that names the session, as Codex
	// wrote it, and empty when the index names none. The session's name is
	// the name of the thread a person started.
	Name    []byte
	Sources []Source
}

// Skipped counts what discovery found and does not collect, so a person is
// told it is there.
type Skipped struct {
	// Compressed counts files Codex compressed. They are not read yet.
	Compressed int
	// Archived counts the files of threads a person archived.
	Archived int
	// Unreadable counts files whose first line is not a thread header this
	// adapter understands.
	Unreadable int
	// Misnamed counts files named as a thread's file begins and ends, whose
	// name does not give one thread's id the way this adapter reads it. A
	// later Codex names the file of a thread a person took back so
	// (rollout_file_name.rs, openai/codex ad64a55). None was measured.
	Misnamed int
	// WithoutFirst counts the files of threads whose session's first thread
	// was not found. A person who archives a conversation moves that thread
	// away, and the threads it started stay behind: 74 files of 19 sessions
	// measured, beside 57 sessions that were whole. What is left of such a
	// session has no prompt and no answer, so the session is not collected.
	WithoutFirst int
	// Own counts sessions that started inside the storage root: a judge
	// evaluator's, which no setting collects. A pass counts them; discovery
	// alone does not know the root.
	Own int
	// Unresolved counts sessions whose directory could not be resolved, so
	// whether it is inside the storage root is not known. They are tried
	// again on the next pass.
	Unresolved int
	// Older counts files a Codex before 0.180 began, and files whose header
	// gives no version this adapter can read. See minMinor.
	Older int
	// Starting counts files whose header Codex has not finished writing, and
	// that were written within headerSettle. An older one is Unreadable.
	// Such a file is read on the next pass, so it is no part of Total. It
	// is counted because the pass has not seen every thread: the file
	// names no session yet, and can be a thread of any.
	Starting int
}

// Total is everything a pass found and did not collect.
func (s Skipped) Total() int {
	return s.Compressed + s.Archived + s.Unreadable + s.Misnamed + s.WithoutFirst + s.Own + s.Unresolved + s.Older
}

// header is the part of a thread's first record that discovery reads.
type header struct {
	Type    string `json:"type"`
	Payload struct {
		ID        string `json:"id"`
		SessionID string `json:"session_id"`
		Parent    string `json:"parent_thread_id"`
		Origin    string `json:"thread_source"`
		AgentPath string `json:"agent_path"`
		Cwd       string `json:"cwd"`
		// OwnFrom is kept as it came. A value that is no count must not
		// make the header unreadable: the thread is then read as one that
		// holds no copy.
		OwnFrom json.RawMessage `json:"subagent_history_start_ordinal"`
		Version string          `json:"cli_version"`
	} `json:"payload"`
}

// Discover lists the sessions under a source root.
//
// Codex writes one file per thread, and a thread's header names the session
// it belongs to. So the walk reads every file's first line and groups the
// files by that name. Nothing is taken from where a file lies: a thread and
// the thread that started it are often filed under different days.
//
// The header's session is the thread a person started, also for a thread two
// levels below it. Of 585 measured threads that another thread started, 581
// named their parent as the session, and the other 4 named their parent's
// parent, which was the thread a person started.
//
// The warnings are directories that could not be read. A pass that met one
// has not seen every session, and says so rather than look complete.
func Discover(root string) ([]Session, Skipped, []error, error) {
	var skipped Skipped
	var warnings []error

	archived, err := os.ReadDir(filepath.Join(root, archivedDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		warnings = append(warnings, fmt.Errorf("codex: %s: %w", filepath.Join(root, archivedDir), err))
	}
	for _, it := range archived {
		if _, ok := threadOf(strings.TrimSuffix(it.Name(), compressedSuffix)); ok && !it.IsDir() {
			skipped.Archived++
		}
	}

	byID := map[string]*Session{}
	visit := func(rel string, it fs.DirEntry) {
		name := it.Name()
		if plain, ok := strings.CutSuffix(name, compressedSuffix); ok {
			if _, ok := threadOf(plain); ok {
				skipped.Compressed++
			}
			return
		}
		thread, ok := threadOf(name)
		if !ok {
			// A file that is plainly a thread's is counted, never passed
			// over in silence. Anything else is not Codex's to explain.
			if strings.HasPrefix(name, rolloutPrefix) && strings.HasSuffix(name, rolloutSuffix) {
				skipped.Misnamed++
			}
			return
		}
		rel = path.Join(rel, name)
		src, cwd, ok, err := readSource(root, rel, thread, &skipped)
		if err != nil {
			warnings = append(warnings, err)
			return
		}
		if !ok {
			return
		}
		s, found := byID[src.Session]
		if !found {
			s = &Session{ID: src.Session}
			byID[src.Session] = s
		}
		if src.Stream == storage.StreamMain {
			s.Cwd = cwd
		}
		s.Sources = append(s.Sources, src)
	}
	// The walk is sessions/<year>/<month>/<day>/<file>, the depth every one
	// of 642 measured files lies at.
	if err := walk(root, sessionsDir, 3, visit, &warnings); err != nil {
		return nil, skipped, warnings, err
	}

	names, err := sessionNames(root)
	if err != nil {
		warnings = append(warnings, err)
	}
	sessions := make([]Session, 0, len(byID))
	for _, s := range byID {
		// A session is collected with the thread a person started, or not
		// at all.
		if !hasMain(s) {
			skipped.WithoutFirst += len(s.Sources)
			continue
		}
		s.Name = names[s.ID]
		sort.Slice(s.Sources, func(i, j int) bool {
			a, b := s.Sources[i], s.Sources[j]
			if (a.Stream == storage.StreamMain) != (b.Stream == storage.StreamMain) {
				return a.Stream == storage.StreamMain
			}
			return a.Stream < b.Stream
		})
		sessions = append(sessions, *s)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	return sessions, skipped, warnings, nil
}

func hasMain(s *Session) bool {
	for _, src := range s.Sources {
		if src.Stream == storage.StreamMain {
			return true
		}
	}
	return false
}

// sessionNames reads the names Codex gave its threads, by thread id: for each,
// the line that names it.
//
// Codex appends a line each time a thread is named, so the last line for an
// id that holds a name is the thread's name (session_index.rs, openai/codex
// ad64a55). All 570 measured lines hold an id, a name and the time of the
// naming, and none repeats an id. A line that does not read is passed over:
// the index names threads, and a thread with no name is still collected.
func sessionNames(root string) (map[string][]byte, error) {
	p := filepath.Join(root, indexFile)
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("codex: %s: %w", p, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxIndexBytes))
	if err != nil {
		return nil, fmt.Errorf("codex: %s: %w", p, err)
	}
	names := map[string][]byte{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var e struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &e) == nil && sessionIDRe.MatchString(e.ID) && e.Name != "" {
			names[e.ID] = line
		}
	}
	return names, nil
}

// walk calls visit for every file that lies depth directories below rel.
//
// A source root with no sessions directory holds no session, which is what a
// machine where Codex never ran looks like. Any other failure to read the top
// directory is an error. Below it, a directory that vanished during the walk
// is normal, since Codex is running, and any other unreadable directory hides
// files and is reported.
func walk(root, rel string, depth int, visit func(rel string, it fs.DirEntry), warnings *[]error) error {
	dir := filepath.Join(root, filepath.FromSlash(rel))
	items, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if rel == sessionsDir {
			return err
		}
		*warnings = append(*warnings, fmt.Errorf("codex: %s: %w", dir, err))
		return nil
	}
	for _, it := range items {
		switch {
		case depth == 0 && it.Type().IsRegular():
			visit(rel, it)
		case depth > 0 && it.IsDir():
			if err := walk(root, path.Join(rel, it.Name()), depth-1, visit, warnings); err != nil {
				return err
			}
		}
	}
	return nil
}

// threadOf reads a thread's id from its file's name.
func threadOf(name string) (string, bool) {
	m := rolloutRe.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// readSource reads one thread's header. It reports false for a file that is
// not a thread this adapter can place in a session, counting why in skipped.
//
// The header must name the thread the file's name does, and must name a
// session. All 754 measured headers do both. A session is never worked out
// from anything else: a file that names none is counted and left alone.
func readSource(root, rel, thread string, skipped *Skipped) (src Source, cwd string, ok bool, err error) {
	p := filepath.Join(root, filepath.FromSlash(rel))
	line, complete, err := firstLine(p)
	if err != nil {
		// Codex removes a file it compressed or archived, so a file that is
		// gone now was listed a moment ago. The next pass sees where it went.
		if errors.Is(err, fs.ErrNotExist) {
			return Source{}, "", false, nil
		}
		return Source{}, "", false, fmt.Errorf("codex: %s: %w", p, err)
	}
	// A first line with no end is a file Codex is creating right now. It is
	// not counted: the next pass reads it whole. Waiting does not help one
	// that has no end within the bound, or one nothing has written for a
	// while: each is counted. While a file is waited for, no session is known
	// to be read to its end, so one waited for without end kept the judge
	// from every session, and nothing named the file.
	if !complete {
		if len(line) < maxHeaderBytes && writtenLately(p) {
			skipped.Starting++
		} else {
			skipped.Unreadable++
		}
		return Source{}, "", false, nil
	}
	var h header
	if json.Unmarshal(line, &h) != nil || h.Type != headerType ||
		h.Payload.ID != thread || !sessionIDRe.MatchString(h.Payload.SessionID) {
		skipped.Unreadable++
		return Source{}, "", false, nil
	}
	if !since(h.Payload.Version, minMinor) {
		skipped.Older++
		return Source{}, "", false, nil
	}
	return Source{
		Path: p, Rel: rel, Session: h.Payload.SessionID, Stream: streamOf(h.Payload.SessionID, thread),
		Thread: thread, Parent: h.Payload.Parent, Origin: h.Payload.Origin, Agent: h.Payload.AgentPath,
		OwnFrom: ownFrom(h.Payload.OwnFrom),
	}, h.Payload.Cwd, true, nil
}

// minMinor is the first minor version of Codex 0 this adapter reads.
//
// What joins a thread to the thread that started it is read by rules
// measured on Codex 0.180 only: where the history copied into it ends,
// which call started it, and what it reported. One of them is known not to
// hold before. A header says where the copy ends, and of 384 measured
// threads of Codex 0.145 to 0.174 whose header gave that place, 159 gave
// one past their last line, and 101 of those held a turn of their own.
// Read by that rule, each was a thread with no step. So a thread of an
// earlier Codex is not read, and a person is told it is there.
//
// A header is written once, when Codex begins the file. A thread an earlier
// Codex began and a later one took up again is still not read.
const minMinor = 180

// ownFrom reads the place a header gives for the thread's own records. A
// header that gives none, or anything that is not a count, reads as 0.
func ownFrom(raw json.RawMessage) uint64 {
	n, err := strconv.ParseUint(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// since reports whether a header's cli_version is Codex 0.<minor> or later.
// A version reads as its first two numbers: 0.180.0 and 0.174.0-alpha.17 are
// 0.180 and 0.174.
func since(version string, minor uint64) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return false
	}
	got, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return false
	}
	return major > 0 || got >= minor
}

// writtenLately reports whether a file was written within headerSettle. It is
// asked after the file was read, so a header finished in between counts as
// lately and is read on the next pass. So does a file that cannot be asked:
// the next pass finds out what became of it.
func writtenLately(p string) bool {
	info, err := os.Stat(p)
	return err != nil || time.Since(info.ModTime()) < headerSettle
}

// firstLine reads a file's first line, without its line end. It reports false
// when the line has no end within maxHeaderBytes, and gives what it read: the
// file is empty, Codex is still writing the line, or the line is longer than
// the bound.
//
// The line is read through a bounded reader rather than a scanner. A scanner
// stops at 64 KB without saying so, and a header reaches 48 KB.
func firstLine(p string) (line []byte, complete bool, err error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	line, err = bufio.NewReader(io.LimitReader(f, maxHeaderBytes)).ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return line, false, nil
		}
		return nil, false, err
	}
	return line[:len(line)-1], true, nil
}
