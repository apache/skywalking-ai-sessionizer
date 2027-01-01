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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/tail"
	"github.com/apache/skywalking-ai-sessionizer/internal/index"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// Collector lands Codex sessions into a storage zone.
type Collector struct {
	SourceRoot string
	Zone       *storage.Zone
	MaxDelta   int64
	Now        func() time.Time
}

// pass carries one session's collection state. The index lives here and not
// on the Collector because it is one session's mutable state.
type pass struct {
	ix    *index.Index
	state *storage.SessionState
	st    *Stats
	now   time.Time
	// unfinished says a source of the session ends in a line not finished
	// yet, which a later pass lands.
	unfinished bool
}

// maxDrainRounds bounds how many windows one source may land in a single pass,
// so a source that grows faster than it is read cannot starve the others.
const maxDrainRounds = 64

// cursorPrefix names a thread's landed files and its cursor. A thread's file
// is its transcript, header included: the header is the file's first line.
// namePrefix names the files that hold what is said about a stream beside
// its transcript, and their cursor: in the stream of the thread a person
// started, the session's name, and in the stream of a review thread, the
// thread that started it.
const (
	cursorPrefix = "transcript"
	namePrefix   = "meta"
)

// Stats summarises one collection pass.
type Stats struct {
	Sessions      int
	SourcesSeen   int
	SourcesLanded int
	Records       int
	Bytes         int64
	// SourcesGone counts files discovery listed that were gone when the pass
	// came to read them.
	SourcesGone int
	Conflicts   int
	// Busy counts sessions skipped because another collector holds their lock.
	Busy int
	// Pending counts sources that still had data when the per-pass drain
	// limit was reached. A non-zero value means the pass was NOT complete.
	Pending int
	// Indexed is the total index entries across every session touched.
	// Reindexed counts entries recovered from landed files because the index
	// had fallen behind them.
	Indexed   int
	Reindexed int
	// Skipped is what discovery found and does not collect.
	Skipped Skipped
	Errors  []error
	// Retired names the sessions found that are retired. Their files are not
	// read, and nothing of them is written.
	Retired []string
	// Changed lists the sessions whose landed data or index moved this pass.
	Changed []string
	// Outcomes say, for every session the pass read, unchanged ones
	// included, whether every source of it was read to its end.
	Outcomes storage.Outcomes
}

// Complete reports whether the pass collected everything available.
func (s *Stats) Complete() bool {
	return s.Pending == 0 && s.Conflicts == 0 && len(s.Errors) == 0
}

// New returns a Collector with the default byte budget when none is given.
func New(sourceRoot string, zone *storage.Zone, maxDelta int64) *Collector {
	if maxDelta <= 0 {
		maxDelta = 2 << 20
	}
	return &Collector{SourceRoot: sourceRoot, Zone: zone, MaxDelta: maxDelta, Now: time.Now}
}

// CollectAll discovers sessions and lands whatever is new in each.
func (c *Collector) CollectAll(filter func(Session) bool) (*Stats, error) {
	sessions, skipped, warnings, err := Discover(c.SourceRoot)
	if err != nil {
		return nil, err
	}
	st := &Stats{Skipped: skipped}
	// A directory that could not be read hides sessions, so the pass must
	// not look complete.
	st.Errors = append(st.Errors, warnings...)
	// So does a file whose header is not written yet. It names no session,
	// and can be a new thread of any: a session read to its end without it
	// is not known to be complete. One that stays so is given up on after
	// headerSettle, and holds nothing back.
	st.Outcomes.Unattributed = len(warnings) > 0 || skipped.Starting > 0
	// No setting collects a session that started inside the storage root:
	// it is a judge evaluator's. The root is made before any collector runs.
	root, err := ownRoot(c.Zone.Root())
	if err != nil {
		return nil, fmt.Errorf("codex: resolving the storage root, which no session collected may work in: %w", err)
	}
	for _, s := range sessions {
		switch originOf(s.Cwd, root) {
		case OriginInside:
			// An outcome the session had from before no longer holds.
			st.Skipped.Own++
			st.Outcomes.Leave(s.ID)
			continue
		case OriginUnknown:
			// Tried again on the next pass; never taken for outside.
			st.Skipped.Unresolved++
			st.Outcomes.Leave(s.ID)
			continue
		}
		if filter != nil && !filter(s) {
			continue
		}
		// Before its lock, which would make its directory again.
		if retired, err := storage.Retired(c.Zone, s.ID); err != nil || retired {
			if err != nil {
				st.Errors = append(st.Errors, fmt.Errorf("session %s: %w", s.ID, err))
			} else {
				st.Retired = append(st.Retired, s.ID)
			}
			continue
		}
		st.Sessions++
		st.Outcomes.Saw(s.ID)
		if err := c.collectSession(s, st); err != nil {
			st.Errors = append(st.Errors, fmt.Errorf("session %s: %w", s.ID, err))
			st.Outcomes.Leave(s.ID)
		}
	}
	return st, nil
}

// collectSession processes one session single-threaded, under its lock, so
// the landed sequence stays monotonic across every stream of the session.
func (c *Collector) collectSession(s Session, st *Stats) error {
	lock, err := storage.LockSession(c.Zone.SessionDir(s.ID))
	if err != nil {
		if errors.Is(err, storage.ErrSessionBusy) {
			st.Busy++
			st.Outcomes.Leave(s.ID)
			return nil
		}
		return err
	}
	defer func() { _ = lock.Unlock() }()

	indexDir := c.Zone.IndexDir(s.ID)
	ixState, err := storage.LoadIndexState(c.Zone.IndexStatePath(s.ID), s.ID)
	if err != nil {
		return err
	}
	statePath := c.Zone.SessionStatePath(s.ID)
	state, err := storage.LoadSessionState(statePath, s.ID)
	if err != nil {
		return err
	}
	if err := state.RecoverNextSeq(c.Zone.SessionDir(s.ID)); err != nil {
		return err
	}
	// Only an index that agrees with its saved state is extended; one that
	// does not is built again.
	ix, ok, err := index.LoadFor(indexDir, s.ID, ixState)
	if err != nil {
		return err
	}
	if !ok {
		ix = index.New(s.ID)
		ixState = storage.NewIndexState(s.ID)
	}
	// Cursors commit per source and the index once per session, so a crash
	// between them leaves landed records the index does not hold. Nothing
	// would land them again, so they are read back from the landed files.
	reindexed := false
	if landedTo := state.NextSeq - 1; ixState.IndexedSeq < landedTo {
		n, rerr := index.Rebuild(c.Zone, s.ID, ix, ixState.IndexedSeq)
		if rerr != nil {
			return rerr
		}
		st.Reindexed += n
		ixState.IndexedSeq = landedTo
		reindexed = true
	}

	p := &pass{ix: ix, state: state, st: st, now: c.Now()}
	changed := false
	conflicts := st.Conflicts
	for _, src := range s.Sources {
		st.SourcesSeen++
		// Drain a source rather than land one window per pass, so a single
		// pass over existing history is complete.
		var landedAny bool
		for round := 0; ; round++ {
			landed, more, err := c.collectSource(src, p)
			if err != nil {
				st.Errors = append(st.Errors, err)
				st.Outcomes.Leave(s.ID)
				break
			}
			landedAny = landedAny || landed
			if !more {
				break
			}
			if round >= maxDrainRounds {
				st.Pending++
				st.Outcomes.Leave(s.ID)
				break
			}
		}
		if landedAny {
			changed = true
			st.SourcesLanded++
		}
		// Right after the thread's own lines, so a round that holds the
		// thread holds what started it. Landed after every thread, it fell
		// in a later round for 53 of 494 measured review threads, and each
		// was first reported as a stream nothing names.
		said, err := c.collectStarter(src, p)
		if err != nil {
			st.Errors = append(st.Errors, err)
			st.Outcomes.Leave(s.ID)
		}
		changed = changed || said
	}
	if st.Conflicts > conflicts || p.unfinished {
		st.Outcomes.Leave(s.ID)
	}
	named, err := c.collectName(s, p)
	if err != nil {
		st.Errors = append(st.Errors, err)
		st.Outcomes.Leave(s.ID)
	}
	changed = changed || named

	// A recovered index is saved even when nothing landed, or the rebuild
	// would repeat on every pass.
	if changed || reindexed {
		st.Changed = append(st.Changed, s.ID)
		ixState.Schema = index.Schema
		ixState.IndexedSeq = state.NextSeq - 1
		ixState.Entries = len(ix.Entries)
		ixState.Blocks = len(ix.Blocks)
		ixState.Strings = ix.Strings.Len()
		if err := ix.Write(indexDir); err != nil {
			return err
		}
		if err := ixState.Save(c.Zone.IndexStatePath(s.ID), p.now); err != nil {
			return err
		}
		st.Indexed += ixState.Entries
	}
	state.LastScan = p.now.UTC().Format(time.RFC3339Nano)
	return state.Save(statePath, p.now)
}

// collectSource lands one window of a thread's file, from where its cursor
// stands. It reports whether anything landed, and whether the file holds
// more complete lines.
//
// A thread's file only grows, so it is read by position. Codex compresses a
// file it has not written for seven days, and removes the plain one. Discovery
// then no longer lists the thread, and its cursor stays where it is: every
// line was read long before. When a person takes the thread up again Codex
// writes the plain file back, the same bytes under a new identity. The read
// checks the bytes before the cursor against the digest the cursor keeps, and
// goes on from there.
func (c *Collector) collectSource(src Source, p *pass) (landed, more bool, err error) {
	st, now := p.st, p.now
	dir := c.Zone.StreamDir(src.Session, src.Stream)
	cursorPath := filepath.Join(dir, cursorPrefix+".cursor")
	cur, err := storage.LoadCursor(cursorPath, storage.CursorAppend, src.Rel)
	if err != nil {
		return false, false, err
	}
	if cur.State == storage.CursorConflict {
		st.Conflicts++
		return false, false, nil // a conflict is sticky until resolved
	}
	// Discovery found the file, so it is not gone, whatever its cursor last
	// said.
	if cur.State == storage.CursorSourceGone {
		cur.State = storage.CursorActive
		if err := cur.Save(cursorPath, now); err != nil {
			return false, false, err
		}
	}

	chunk, err := tail.Append(src.Path, cur, c.MaxDelta)
	switch {
	case errors.Is(err, tail.ErrSourceGone):
		return false, false, markGone(cur, cursorPath, st, now)
	case err != nil:
		var ce *tail.ConflictError
		if errors.As(err, &ce) {
			cur.State = storage.CursorConflict
			st.Conflicts++
			_ = cur.Save(cursorPath, now)
		}
		return false, false, err
	}
	if len(chunk.Lines) == 0 {
		if int64(chunk.NewOffset) < chunk.Size {
			p.unfinished = true
		}
		if chunk.Moved {
			// The same bytes under a new identity. Record it now, or every
			// later pass verifies the tail window again.
			cur.Dev, cur.Ino = chunk.Dev, chunk.Ino
			cur.Size, cur.MTime = chunk.Size, chunk.MTime
			return false, false, cur.Save(cursorPath, now)
		}
		return false, false, nil
	}

	// A note names the thread it came from by a path. The file says which
	// thread a path is, in lines that can lie before this window.
	src.Started, err = startedThreads(src, chunk.Lines)
	if err != nil {
		if os.IsNotExist(err) {
			return false, false, markGone(cur, cursorPath, st, now)
		}
		return false, false, err
	}

	lines, newOffset, newOrd, more := chunk.Lines, chunk.NewOffset, chunk.NewOrd, chunk.More
	seq := p.state.Take()
	name := storage.LandedName(cursorPrefix, storage.Stamp(now), seq)
	hdr := &sessiondata.Header{
		H: 1, Seq: seq, At: now.UTC().Format(time.RFC3339Nano),
		Kind: sessiondata.KindTranscript, Adapter: Name + "/" + Version, Dialect: Dialect,
		Src: src.Rel, Session: src.Session, Stream: src.Stream,
	}
	// A record is larger than its line, so the file ends where the converted
	// records reach the budget, and the cursor stops before the first line
	// left out.
	cut, err := sessiondata.NewCut(hdr, c.MaxDelta)
	if err != nil {
		p.state.GiveBack(seq)
		return false, false, err
	}
	var recs []*sessiondata.Record
	for _, ln := range lines {
		rec := Convert(src, ln.Ord, ln.Off, ln.Bytes)
		ok, err := cut.Take(rec)
		if err != nil {
			p.state.GiveBack(seq)
			return false, false, err
		}
		if !ok {
			break
		}
		recs = append(recs, rec)
	}
	switch {
	case len(recs) < len(lines):
		newOffset, newOrd, more = lines[len(recs)].Off, lines[len(recs)].Ord-1, true
		lines = lines[:len(recs)]
	case !more && int64(newOffset) < chunk.Size:
		p.unfinished = true
	}

	// The digest the cursor keeps is taken before anything lands. Codex can
	// compress or archive the file at any moment, and removes the plain one.
	// Taken after the landing, a file gone by then left the cursor with no
	// digest, and the same bytes written back under a new identity could
	// not be checked against it: the source was held as a conflict for
	// ever. A file gone now has landed nothing, so nothing is lost by
	// leaving it for the pass that finds it again.
	digest, err := tail.DigestAt(src.Path, int64(newOffset))
	if err != nil {
		p.state.GiveBack(seq)
		if os.IsNotExist(err) {
			return false, false, markGone(cur, cursorPath, st, now)
		}
		return false, false, err
	}

	var written int64
	var staged index.Staged
	err = storage.WriteAtomic(filepath.Join(dir, name), storage.PermLanded, func(w io.Writer) error {
		rw, err := sessiondata.NewWriter(w, hdr)
		if err != nil {
			return err
		}
		rw.Budget(c.MaxDelta)
		for row, ln := range lines {
			rec := recs[row]
			if err := rw.Write(rec); err != nil {
				return err
			}
			written += int64(len(ln.Bytes))
			// The index is built from the converted record, so it holds no
			// Codex field.
			staged.Add(index.FromRecord(p.ix, hdr, rec, uint32(seq), uint32(row+1)))
		}
		return rw.Close()
	})
	if err != nil {
		p.state.GiveBack(seq)
		return false, false, err
	}
	p.ix.AppendStaged(&staged)

	// Land before committing the cursor. A crash between the two lands the
	// same records again, and loses none.
	cur.Dev, cur.Ino = chunk.Dev, chunk.Ino
	cur.Offset, cur.Ord = newOffset, newOrd
	cur.TailSHA256 = digest
	cur.Size, cur.MTime = chunk.Size, chunk.MTime
	cur.LastSeq, cur.State = seq, storage.CursorActive
	st.Records += len(lines)
	st.Bytes += written
	return true, more, cur.Save(cursorPath, now)
}

// collectName lands a session's name, when it is new or has changed. It
// reports whether anything landed.
//
// Codex keeps a thread's name in an index of its own, not in the thread's
// file, and writes a new line there when a person renames the thread. The
// line lands as what the runtime recorded about the session's agent, an
// agent_meta file of the main stream, each time its bytes change. The latest
// one landed names the conversation. A name Codex removed lands nothing, so
// the conversation keeps the last name it had.
//
// Codex names a thread some time after it starts, and some it never names:
// 10 of the 57 measured, 9 of them runs of codex exec. Its own list then
// shows what the person first typed, so the first line of that stands in
// until the index names the session. It is looked for only while the session
// has no name landed.
func (c *Collector) collectName(s Session, p *pass) (bool, error) {
	dir := c.Zone.StreamDir(s.ID, storage.StreamMain)
	cursorPath := filepath.Join(dir, namePrefix+".cursor")
	cur, err := storage.LoadCursor(cursorPath, storage.CursorSnapshot, indexFile)
	if err != nil {
		return false, err
	}
	line, src, name := s.Name, indexFile, indexName(s.Name)
	if len(line) == 0 {
		main, found := mainSource(s)
		if !found || cur.ContentSHA256 != "" {
			return false, nil
		}
		if line, err = firstInput(main.Path); err != nil {
			return false, err
		}
		if name = inputName(line); name == "" {
			return false, nil
		}
		src = main.Rel
	}
	sum := sha256.Sum256(line)
	digest := hex.EncodeToString(sum[:])
	if digest == cur.ContentSHA256 {
		return false, nil
	}
	seq, err := c.landMeta(s.ID, storage.StreamMain, src, nameRecord(line, name), p)
	if err != nil {
		return false, err
	}
	cur.ContentSHA256 = digest
	cur.LastSeq, cur.State = seq, storage.CursorActive
	p.st.Records++
	p.st.Bytes += int64(len(line))
	return true, cur.Save(cursorPath, p.now)
}

// landMeta lands one record as an agent_meta file of a stream, read from
// src, and gives the sequence it landed under.
func (c *Collector) landMeta(session, stream, src string, rec *sessiondata.Record, p *pass) (uint64, error) {
	seq := p.state.Take()
	hdr := &sessiondata.Header{
		H: 1, Seq: seq, At: p.now.UTC().Format(time.RFC3339Nano),
		Kind: sessiondata.KindAgentMeta, Adapter: Name + "/" + Version, Dialect: Dialect,
		Src: src, Session: session, Stream: stream,
	}
	var staged index.Staged
	dir := c.Zone.StreamDir(session, stream)
	err := storage.WriteAtomic(filepath.Join(dir, storage.LandedName(namePrefix, storage.Stamp(p.now), seq)), storage.PermLanded,
		func(w io.Writer) error {
			rw, err := sessiondata.NewWriter(w, hdr)
			if err != nil {
				return err
			}
			rw.Budget(c.MaxDelta)
			if err := rw.Write(rec); err != nil {
				return err
			}
			staged.Add(index.FromRecord(p.ix, hdr, rec, uint32(seq), 1))
			return rw.Close()
		})
	if err != nil {
		p.state.GiveBack(seq)
		return 0, err
	}
	p.ix.AppendStaged(&staged)
	return seq, nil
}

// collectStarter lands what the header of a thread no call started says
// started it, as an agent_meta file of the thread's own stream. It reports
// whether it landed one.
//
// Codex starts a thread by itself to review a step, and starts one for a
// review a person asked for. No record of the thread it came from names such
// a thread: 0 of 580 measured of the first, and 0 of 2 of the second. The
// thread's own header does name where it came from. A header is a line of a
// transcript, and assembly reads who started a stream from a file of this
// kind only, where it takes a stream named by the one that started it as
// joined, with no call found. So the fact is landed once more, by itself.
//
// Only such a thread gets one: one that names the thread it came from and
// is no agent's. A thread a call started is an agent's, and is named by the
// notice of that call, which says more: the call as well as the thread.
//
// It lands once, after the first lines of the thread have: a file that says
// who started a stream is of no use to a reader without the stream.
func (c *Collector) collectStarter(src Source, p *pass) (bool, error) {
	if src.Parent == "" || src.Agent != "" {
		return false, nil
	}
	dir := c.Zone.StreamDir(src.Session, src.Stream)
	lines, err := storage.LoadCursor(filepath.Join(dir, cursorPrefix+".cursor"), storage.CursorAppend, src.Rel)
	if err != nil {
		return false, err
	}
	if lines.LastSeq == 0 {
		return false, nil
	}
	cursorPath := filepath.Join(dir, namePrefix+".cursor")
	cur, err := storage.LoadCursor(cursorPath, storage.CursorSnapshot, src.Rel)
	if err != nil {
		return false, err
	}
	rec, said := starterRecord(src)
	sum := sha256.Sum256(said)
	digest := hex.EncodeToString(sum[:])
	if digest == cur.ContentSHA256 {
		return false, nil
	}
	seq, err := c.landMeta(src.Session, src.Stream, src.Rel, rec, p)
	if err != nil {
		return false, err
	}
	cur.ContentSHA256 = digest
	cur.LastSeq, cur.State = seq, storage.CursorActive
	p.st.Records++
	p.st.Bytes += int64(len(said))
	return true, cur.Save(cursorPath, p.now)
}

func mainSource(s Session) (Source, bool) {
	for _, src := range s.Sources {
		if src.Stream == storage.StreamMain {
			return src, true
		}
	}
	return Source{}, false
}

// maxInputBytes bounds the search for the first thing a person typed. In the
// 57 measured threads a person started it was on line 8 to 16 and ended
// within 1,967,260 bytes, most of them the system prompt and the tools.
const maxInputBytes = 16 << 20

// firstInput finds the line of a thread's file that holds the first thing a
// person typed, and gives it without its line end. It gives nothing when no
// such line is whole within maxInputBytes: the person has typed nothing yet,
// or the line is still being written.
func firstInput(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		// Codex removes a file it compressed. The next pass no longer finds
		// the thread.
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxInputBytes))
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if isInput(line) {
			return bytes.TrimRight(line, "\r\n"), nil
		}
	}
}

func markGone(cur *storage.Cursor, cursorPath string, st *Stats, now time.Time) error {
	st.SourcesGone++
	if cur.State == storage.CursorSourceGone {
		return nil
	}
	cur.State = storage.CursorSourceGone
	return cur.Save(cursorPath, now)
}
