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

package view

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/providerbody"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionflow"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionview"
)

// step is one node as a reader meets it.
// step and edge are the Conversation View's node and edge: the page serves
// the same shape the view is made of, so there is one definition.
type (
	step = sessionview.Node
	edge = sessionview.Edge
)

const preview = 2000

// refsUnder collects every landed position the subtree reads content from.
func (c *Conversation) refsUnder(n *sessionflow.Node) []*sessionflow.Ref {
	var out []*sessionflow.Ref
	var walk func(*sessionflow.Node)
	walk = func(x *sessionflow.Node) {
		// A call carries no content, but its own record may carry what a
		// reader withholds, and is read for that alone.
		if x.Kind == model.KindLLMCall && x.Ref != nil {
			out = append(out, x.Ref)
		}
		if carriesContent(x.Kind) {
			if x.Ref != nil {
				out = append(out, x.Ref)
			}
			// refs[0] is the request and refs[1] is the result; both are read.
			for i := range x.Refs {
				out = append(out, &x.Refs[i])
			}
		}
		if r := usageAt(x); r != nil {
			out = append(out, r)
		}
		for _, k := range c.View.Children(x.ID) {
			walk(k)
		}
	}
	walk(n)
	return out
}

// Records reads many landed positions with one pass per file, whole. A
// reader that needs what several records of one call say, such as the usage
// a call recorded on each of its fragments, reads them at once this way. A
// record that cannot be read is left out; a snapshot's reader uses
// RecordsChecked, and a failure here still stops the snapshot's command.
func (c *Conversation) Records(refs []sessionflow.Ref) map[[2]uint64]*sessiondata.Record {
	out, _ := c.RecordsChecked(refs)
	return out
}

// RecordsChecked is Records for a reader that must know of every failure: on
// a pulled snapshot every file read is read whole, and a record that cannot
// be read is an error, never one left out.
func (c *Conversation) RecordsChecked(refs []sessionflow.Ref) (map[[2]uint64]*sessiondata.Record, error) {
	ptrs := make([]*sessionflow.Ref, len(refs))
	for i := range refs {
		ptrs[i] = &refs[i]
	}
	return c.recordsChecked(ptrs, nil)
}

// records reads many landed positions with one pass per file. A record
// carrying any of the hide names is withheld as it is read. What cannot be
// read is left out.
func (c *Conversation) records(refs []*sessionflow.Ref, hide []string) map[[2]uint64]*sessiondata.Record {
	out, _ := c.recordsChecked(refs, hide)
	return out
}

// recordsChecked is records with every failure returned. On an ordinary
// root a file that cannot be read is passed over, as it always was, and the
// first such failure returned. On a pulled snapshot each file is read whole,
// and any failure stops the read.
func (c *Conversation) recordsChecked(refs []*sessionflow.Ref, hide []string) (map[[2]uint64]*sessiondata.Record, error) {
	if c.snap != nil {
		return c.snapshotRecords(refs, hide)
	}
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	hidden := hiddenSet(hide)
	want := map[uint64]map[uint64]bool{}
	for _, r := range refs {
		if r == nil {
			continue
		}
		if want[r.Seq] == nil {
			want[r.Seq] = map[uint64]bool{}
		}
		want[r.Seq][r.Row] = true
	}
	out := map[[2]uint64]*sessiondata.Record{}
	for seq, rows := range want {
		path, err := c.landedPath(seq)
		if err != nil {
			keep(err)
			continue
		}
		f, err := sessiondata.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			// A removal deleted the landed file after its path was found:
			// its skeleton has its place now.
			if path, err = c.rescan(seq); err == nil {
				f, err = sessiondata.Open(path)
			}
		}
		if err != nil {
			keep(err)
			continue
		}
		rd, err := sessiondata.NewReader(f)
		if err != nil {
			keep(err)
			f.Close()
			continue
		}
		left := len(rows)
		for i := uint64(1); left > 0; i++ {
			rec, rerr := rd.Next()
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					keep(rerr)
				}
				break
			}
			if rows[i] {
				withholdRecord(rec, hidden)
				out[[2]uint64{seq, i}] = rec
				left--
			}
		}
		f.Close()
	}
	return out, first
}

// snapshotRecords reads a snapshot's records: each file named by the frozen
// inventory, whole, and every row asked for must be there.
func (c *Conversation) snapshotRecords(refs []*sessionflow.Ref, hide []string) (map[[2]uint64]*sessiondata.Record, error) {
	hidden := hiddenSet(hide)
	want := map[uint64]map[uint64]bool{}
	for _, r := range refs {
		if r == nil {
			continue
		}
		if want[r.Seq] == nil {
			want[r.Seq] = map[uint64]bool{}
		}
		want[r.Seq][r.Row] = true
	}
	out := map[[2]uint64]*sessiondata.Record{}
	for seq, rows := range want {
		// The frozen inventory is the only place a snapshot's files are
		// looked for: nothing rescans its session.
		path, ok := c.paths[seq]
		if !ok {
			return nil, c.snap.evidenceError("the chain names sequence %d, which the snapshot does not hold", seq)
		}
		w, err := c.readSnapshot(seq, path)
		if err != nil {
			return nil, err
		}
		recs := w.recs
		for row := range rows {
			if row == 0 || row > uint64(len(recs)) {
				return nil, c.snap.evidenceError("%s holds no row %d, which the chain names", path, row)
			}
			rec := recs[row-1]
			withholdRecord(rec, hidden)
			out[[2]uint64{seq, row}] = rec
		}
	}
	return out, nil
}

// withoutProviderBodies drops the attribute a call carries its bodies in.
//
// The document gives them a field of their own, provider_bodies on the step, so
// leaving them in the attributes as well would say the same thing twice, in two
// shapes. Every other attribute travels as the round wrote it.
func withoutProviderBodies(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var a map[string]json.RawMessage
	if json.Unmarshal(raw, &a) != nil {
		return raw
	}
	if _, has := a[sessionflow.ProviderBodiesAttr]; !has {
		return raw
	}
	delete(a, sessionflow.ProviderBodiesAttr)
	if len(a) == 0 {
		return nil
	}
	out, err := json.Marshal(a)
	if err != nil {
		return raw
	}
	return out
}

// step renders one node and everything under it.
func (c *Conversation) step(n *sessionflow.Node, depth int, recs map[[2]uint64]*sessiondata.Record, hidden map[string]bool) step {
	out := step{
		ID: n.ID, Kind: n.Kind, Parent: n.Parent, Stream: n.Stream,
		At: Millis(c.Time(n)), Ref: n.Ref, Refs: n.Refs, Attrs: withoutProviderBodies(n.Attrs),
	}
	// Both directions together, in the order the relations happened, so the
	// same fold renders the same edges in the same order every time; a
	// relation from a node to itself appears once in each direction.
	for _, r := range c.from[n.ID] {
		out.Edges = append(out.Edges, edge{Type: r.Type, Other: r.To, Dir: "out", Quality: r.Quality, Via: r.Via, ID: r.ID})
	}
	for _, r := range c.to[n.ID] {
		out.Edges = append(out.Edges, edge{Type: r.Type, Other: r.From, Dir: "in", Quality: r.Quality, Via: r.Via, ID: r.ID})
	}
	out.Edges = inOrder(out.Edges, func(e edge) point { return c.relationPoint(c.View.Relations[e.ID]) },
		func(a, b edge) bool {
			if a.ID != b.ID {
				return a.ID < b.ID
			}
			return a.Dir < b.Dir
		})
	// The content a reader sees, taken from the part this node points at.
	//
	// Only a leaf carries content. A provider call is a container - its text,
	// its reasoning and its tools are its children - so filling it from the
	// record it starts at would show a tool's command as the call's own words.
	if n.Ref != nil && carriesContent(n.Kind) {
		if rec := recs[[2]uint64{n.Ref.Seq, n.Ref.Row}]; rec != nil {
			fill(&out, rec, n.Ref.Block)
			fillDuration(&out, n, rec)
			// What else the record says, copied once so a viewer never
			// opens a landed file: its flags and what the conversion left out.
			// A reason is landed as a code and given here in words, so no
			// viewer needs the table of them.
			out.Flags, out.Dropped = rec.Flags, sessiondata.InWords(rec.Dropped)
			markWithheld(&out, rec, hidden, partOf(rec, n.Ref.Block) == nil)
		}
		// A tool use is one step carrying request and result. The request is
		// refs[0]; anything after it is what came back.
		for i := 1; i < len(n.Refs); i++ {
			r := n.Refs[i]
			if rec := recs[[2]uint64{r.Seq, r.Row}]; rec != nil && out.Result == "" {
				fillResult(&out, rec, r.Block)
			}
		}
		c.fillRequestToResult(&out, n)
	}
	// A call shows no content of its own, so it takes only the flags a reader
	// may withhold. A model call that never finished can land the request it
	// was sent, and a reader withholding that is told so.
	if n.Ref != nil && n.Kind == model.KindLLMCall {
		if rec := recs[[2]uint64{n.Ref.Seq, n.Ref.Row}]; rec != nil {
			if flags := slices.DeleteFunc(slices.Clone(rec.Flags), func(f string) bool { return !sessiondata.IsWithholdable(f) }); len(flags) > 0 {
				out.Flags = flags
			}
			markWithheld(&out, rec, hidden, true)
		}
	}
	// A call's token counts come from the one record usage_at names. Never
	// from summing fragments: a main transcript stamps usage on every one.
	if r := usageAt(n); r != nil {
		if rec := recs[[2]uint64{r.Seq, r.Row}]; rec != nil && rec.Usage != nil {
			out.Usage, out.Model = rec.Usage, rec.Model
		}
	}
	if depth < 12 {
		for _, k := range c.View.Children(n.ID) {
			out.Children = append(out.Children, c.step(k, depth+1, recs, hidden))
		}
	}
	return out
}

// usageAt is the record an llm.call's usage is read from, named by the
// assembler in the node's attrs, or nil for any other node.
func usageAt(n *sessionflow.Node) *sessionflow.Ref {
	if n.Kind != model.KindLLMCall || len(n.Attrs) == 0 {
		return nil
	}
	var a struct {
		UsageAt *sessionflow.Ref `json:"usage_at"`
	}
	if json.Unmarshal(n.Attrs, &a) != nil || a.UsageAt == nil {
		return nil
	}
	return a.UsageAt
}

// fill takes a step's readable content from the record it points at.
func fill(s *step, rec *sessiondata.Record, block *int) {
	p := partOf(rec, block)
	if p == nil {
		s.Text = clip(readable(rec))
		// A step that stands on a whole record reads every part of it, so
		// one part too large to land, such as a screenshot pasted beside a
		// sentence, makes the step say so. Its text is what landed. A
		// removed record says it was removed, which covers every part.
		for _, part := range rec.Parts {
			switch {
			case part.State == model.ContentRemoved:
				s.State = model.ContentRemoved
			case part.State == model.ContentTooLarge && s.State != model.ContentRemoved:
				s.State = model.ContentTooLarge
			}
		}
		return
	}
	s.Name, s.Failed, s.State, s.Bytes = p.Name, p.Failed, p.State, p.Bytes
	switch {
	case p.Text != "":
		s.Text = clip(p.Text)
	case len(p.Data) > 0:
		// A wrapped human message reads as the message, not as its wrapper,
		// from this part's own data alone. Any other data reads as itself:
		// a tool call that shares a record with the agent's prose is its
		// arguments, never that prose. Measured on a local root, 10 of 25
		// LangChain tool calls shared a record with text, and 3 of 109,397
		// Claude Code ones.
		if t := queuedPrompt(p.Data); t != "" {
			s.Text = clip(t)
		} else {
			s.Text = clip(string(p.Data))
		}
	}
}

// fillRequestToResult reports the interval between the request record and the
// result record, where an exact identifier ties the two together.
//
// The assembler says timing is unavailable, and that stays true: the runtime
// does not report how long the tool ran. This is a different and smaller
// claim - the two records are joined on the tool-use identifier, so the time
// between them is attributable to this call rather than guessed from whatever
// was written next. Where the join is anything less than exact, nothing is
// reported at all.
func (c *Conversation) fillRequestToResult(out *step, n *sessionflow.Node) {
	if len(n.Refs) < 2 {
		return
	}
	var a struct {
		Join string `json:"result_join"`
	}
	if len(n.Attrs) > 0 {
		_ = json.Unmarshal(n.Attrs, &a)
	}
	if a.Join != model.ExactUnique {
		return
	}
	from := c.at[[2]uint64{n.Refs[0].Seq, n.Refs[0].Row}]
	to := c.at[[2]uint64{n.Refs[1].Seq, n.Refs[1].Row}]
	if from == 0 || to == 0 || to < from {
		return
	}
	out.RequestToResultMS = durationMillis(to - from)
	out.RequestToResultBy = a.Join
}

// partOf is the one part a step reads: the part its reference names, or
// the only part when it names none; nil when it names none of several.
func partOf(rec *sessiondata.Record, block *int) *sessiondata.Part {
	if block != nil && *block < len(rec.Parts) {
		return &rec.Parts[*block]
	}
	if len(rec.Parts) == 1 {
		return &rec.Parts[0]
	}
	return nil
}

// fillResult takes what a tool sent back from the record it points at.
func fillResult(s *step, rec *sessiondata.Record, block *int) {
	var p *sessiondata.Part
	if block != nil && *block < len(rec.Parts) {
		p = &rec.Parts[*block]
	} else {
		// The result part of the record, whichever block holds it.
		for i := range rec.Parts {
			if rec.Parts[i].Kind == sessiondata.PartResult {
				p = &rec.Parts[i]
				break
			}
		}
	}
	if p == nil {
		return
	}
	s.ResultState, s.ResultBytes = p.State, p.Bytes
	if p.Failed != nil && s.Failed == nil {
		s.Failed = p.Failed
	}
	switch {
	case p.Text != "":
		s.Result = clip(p.Text)
	case len(p.Data) > 0:
		s.Result = clip(string(p.Data))
	}
}

// fillDuration reports a duration only where the runtime measured one.
//
// Nothing here is inferred from the gap between two records. A step whose
// source does not report a duration keeps none, and the reader is told so
// rather than shown a number that was calculated.
func fillDuration(s *step, n *sessionflow.Node, rec *sessiondata.Record) {
	if n.Kind != model.KindTurnDuration {
		return
	}
	// The runtime reports this as a whole record rather than as readable
	// text, so it arrives as a data part. Text() sees no text part and
	// returns nothing; the bytes are what has to be read.
	var probe struct {
		DurationMS int64 `json:"durationMs"`
	}
	ok := false
	for _, raw := range candidates(rec) {
		if json.Unmarshal(raw, &probe) == nil && probe.DurationMS != 0 {
			ok = true
			break
		}
	}
	if !ok {
		return
	}
	s.DurationMS = probe.DurationMS
	var a struct {
		MeasuredBy string `json:"measured_by"`
	}
	if len(n.Attrs) > 0 {
		_ = json.Unmarshal(n.Attrs, &a)
	}
	s.DurationHow = a.MeasuredBy
	// The raw record is not what a reader wants to see for a duration.
	s.Text = ""
}

// readable returns what a person would read in a record.
//
// A message someone typed while the agent was working does not arrive as
// text. The runtime wraps it in a queued_command envelope and lands it as a
// data part, so Text() finds nothing and the card shows the envelope instead
// of the sentence. The words are in there; this is where they are taken out.
func readable(rec *sessiondata.Record) string {
	if t := strings.TrimSpace(rec.Text()); t != "" {
		return t
	}
	for _, raw := range candidates(rec) {
		if t := queuedPrompt(raw); t != "" {
			return t
		}
	}
	return ""
}

// queuedPrompt is the sentence inside one queued_command envelope, or empty
// when raw is not one.
func queuedPrompt(raw []byte) string {
	var env struct {
		Type   string `json:"type"`
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Type != "queued_command" {
		return ""
	}
	var out []string
	for _, p := range env.Prompt {
		if p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// candidates returns every place a record's own JSON may be found.
func candidates(rec *sessiondata.Record) [][]byte {
	var out [][]byte
	for i := range rec.Parts {
		if len(rec.Parts[i].Data) > 0 {
			out = append(out, rec.Parts[i].Data)
		}
		if t := rec.Parts[i].Text; t != "" {
			out = append(out, []byte(t))
		}
	}
	if t := rec.Text(); t != "" {
		out = append(out, []byte(t))
	}
	return out
}

// carriesContent reports whether a step is something a reader reads, rather
// than something that contains what they read.
func carriesContent(kind string) bool {
	switch kind {
	case model.KindLLMCall, model.KindSession, model.KindSegment,
		model.KindStream, model.KindEpoch, model.KindTalk, model.KindRun,
		// A card says what two requests' histories hold, from its
		// attributes; the record it stands at is its call's.
		model.KindHistoryChange:
		return false
	}
	return true
}

// clip keeps the longest prefix of whole characters within the preview
// budget, so a preview never ends in a broken character.
func clip(t string) string {
	if len(t) <= preview {
		return t
	}
	cut := preview
	for cut > 0 && !utf8.RuneStart(t[cut]) {
		cut--
	}
	return t[:cut]
}

func (s *Server) apiRecord(w http.ResponseWriter, id string, seq, row uint64, hide []string) {
	c, err := s.Load(id)
	if err != nil {
		fail(w, err, loadStatus(err))
		return
	}
	rec, kind, err := c.record(seq, row)
	if err != nil {
		fail(w, err, http.StatusNotFound)
		return
	}
	// A body record carries no flag, and a request holds both things a
	// reader may withhold, so it is refused here as the files endpoint
	// refuses its file.
	if kind == sessiondata.KindProviderBody && len(hide) > 0 {
		fail(w, errBodiesWithheld(hide), http.StatusForbidden)
		return
	}
	// The record as landed, and nothing around it: the renderer prints it
	// whole and reads its dropped list off the top. A record this reader
	// withholds keeps its envelope and loses its content.
	withholdRecord(rec, hiddenSet(hide))
	writeJSON(w, rec)
}

// maxFileSeqs bounds one read. A call's bodies are a handful of files, so a
// request naming more than this is not the page asking.
const maxFileSeqs = 32

// maxFileBytes bounds what one read holds. The files are read whole, encoded
// whole and written whole, so the bytes are held several times over; without a
// budget a handful of oversize files would be a way to exhaust this process.
const maxFileBytes = 64 << 20

// apiFiles serves provider body files whole, by sequence: how the Prompt tab
// gets the provider bodies a call points at. A body is cut across the files
// up to the one it names, so a reader asks for a run of them at once rather
// than one by one.
//
// The bytes travel as base64 in a JSON array, not framed by length the way the
// OAP's route frames them. That route serves a browser it does not own and a
// body of any size; this one serves the page beside it, and the simple shape
// costs a third more bytes over a loopback connection to save the page parsing
// a framed stream by hand.
//
// A sequence with no landed file is left out rather than refused: the renderer
// reports which files it did not get, and one missing file does not spoil the
// rest. A file retention removed is served as its skeleton, which keeps every
// body's place, with what the session's store kept of it under "kept": the
// body of a record kept as a chain tip, by the record's id, and each removed
// piece a later body cites, by its SHA-256. The renderer rebuilds a body that
// landed after the removal from them, as asz does, and says a body it cannot
// was removed. A file of any other kind is refused: a transcript served whole would
// carry what the document and the record endpoint withhold, and the Prompt
// tab reads provider body files only. A reader that withholds anything is
// served no file at all, since a request carries the system prompt and the
// tool schemas again, and a body is served whole or not at all.
func (s *Server) apiFiles(w http.ResponseWriter, id string, q url.Values, hide []string) {
	// A conversation that does not exist is not found for every reader, as
	// the document and the record endpoints answer, before any is refused.
	c, err := s.Load(id)
	if err != nil {
		fail(w, err, loadStatus(err))
		return
	}
	if len(hide) > 0 {
		fail(w, errBodiesWithheld(hide), http.StatusForbidden)
		return
	}
	// The renderer names the session it is reading for. This viewer serves one
	// session's files, so a different name is a question it cannot answer.
	if want := q.Get("session"); want != "" && want != c.Session {
		fail(w, fmt.Errorf("view: %s is not the session of this conversation", want), http.StatusBadRequest)
		return
	}
	seqs := q["seq"]
	if len(seqs) == 0 {
		fail(w, fmt.Errorf("view: no seq asked for"), http.StatusBadRequest)
		return
	}
	if len(seqs) > maxFileSeqs {
		fail(w, fmt.Errorf("view: %d sequences asked for, at most %d a request", len(seqs), maxFileSeqs), http.StatusBadRequest)
		return
	}
	out := make([]map[string]any, 0, len(seqs))
	seen := map[uint64]bool{}
	var held int64
	budget := s.MaxFileBytes
	if budget <= 0 {
		budget = maxFileBytes
	}
	for _, text := range seqs {
		seq, perr := strconv.ParseUint(text, 10, 64)
		if perr != nil || seq == 0 {
			fail(w, fmt.Errorf("view: %q is not a sequence", text), http.StatusBadRequest)
			return
		}
		// A repeat would be read and held again, and the reader gains nothing
		// from a second copy of a file it already has.
		if seen[seq] {
			continue
		}
		seen[seq] = true
		path, lerr := c.landedPath(seq)
		if lerr != nil {
			continue
		}
		if c.snap != nil {
			// A snapshot's file is read whole and checked, and a failure is
			// damage the page is told of, never a file left out.
			read, err := c.readSnapshot(seq, path)
			if err != nil {
				fail(w, err, http.StatusInternalServerError)
				return
			}
			if read.hdr.Kind != sessiondata.KindProviderBody {
				fail(w, fmt.Errorf("view: sequence %d is a %s file. Only provider body files are served whole", seq, read.hdr.Kind), http.StatusBadRequest)
				return
			}
			// What the store keeps of a skeleton counts toward the budget,
			// as on any other root, before any of it is read.
			size := int64(len(read.data))
			var want keptWant
			if sessiondata.IsSkeleton(path) {
				if want, err = keptWanted(read.data, c.store()); err != nil {
					fail(w, c.snap.evidenceError("%s: %v", path, err), http.StatusInternalServerError)
					return
				}
				size += want.bytes
			}
			if len(out) > 0 && held+size > budget {
				break
			}
			held += size
			file := map[string]any{"seq": seq, "file": filepath.Base(path), "bytes": base64.StdEncoding.EncodeToString(read.data)}
			if len(want.bodies)+len(want.pieces) > 0 {
				kept, err := c.keptOf(want)
				if err != nil {
					fail(w, c.snap.evidenceError("%s: the store: %v", path, err), http.StatusInternalServerError)
					return
				}
				if len(kept) > 0 {
					file["kept"] = kept
				}
			}
			out = append(out, file)
			continue
		}
		body, kind, rerr := readProviderBody(path)
		if os.IsNotExist(rerr) {
			// A removal deleted the landed file after its path was found:
			// its skeleton has its place now.
			if again, err := c.rescan(seq); err == nil && again != path {
				path = again
				body, kind, rerr = readProviderBody(path)
			}
		}
		if rerr == nil && kind != sessiondata.KindProviderBody {
			fail(w, fmt.Errorf("view: sequence %d is a %s file. Only provider body files are served whole", seq, kind), http.StatusBadRequest)
			return
		}
		if rerr != nil {
			// A file that is gone is left out, as an unknown sequence is: the
			// renderer says which it did not get. A file whose header does
			// not read is not known to be a body, so it is refused like any
			// other file that is not one, and asking again will not change
			// that. Anything else, a permission or an I/O failure, is this
			// server's problem and is reported, so a reader can ask again
			// rather than being told the file is absent.
			if os.IsNotExist(rerr) {
				continue
			}
			if errors.Is(rerr, errNoHeader) {
				fail(w, fmt.Errorf("view: sequence %d: %w. Only provider body files are served whole", seq, rerr), http.StatusBadRequest)
				return
			}
			fail(w, rerr, http.StatusInternalServerError)
			return
		}
		// A landed file may be large and the whole answer is held in memory to
		// be encoded, so the run stops at a budget rather than reading whatever
		// is asked for. What is left out the page asks for again. What the
		// store kept of a skeleton is measured by the sizes its records name,
		// for what the store has, before any of it is read. A file that does
		// not fit the budget on its own is served alone, first in its answer,
		// so every file can be had.
		size := int64(len(body))
		var want keptWant
		if sessiondata.IsSkeleton(path) {
			if want, rerr = keptWanted(body, c.store()); rerr != nil {
				fail(w, rerr, http.StatusInternalServerError)
				return
			}
			size += want.bytes
		}
		if len(out) > 0 && held+size > budget {
			break
		}
		held += size
		var kept map[string]map[string]string
		if len(want.bodies)+len(want.pieces) > 0 {
			if kept, rerr = c.keptOf(want); rerr != nil {
				fail(w, rerr, http.StatusInternalServerError)
				return
			}
		}
		file := map[string]any{
			"seq":   seq,
			"file":  filepath.Base(path),
			"bytes": base64.StdEncoding.EncodeToString(body),
		}
		if len(kept) > 0 {
			file["kept"] = kept
		}
		out = append(out, file)
	}
	writeJSON(w, out)
}

// keptWant is what the store keeps of a skeleton's records: the body of each
// record kept as a chain tip, by its id and digest, and each removed piece, by
// digest, each once, with the bytes their records say they hold.
type keptWant struct {
	bodies map[string]string
	pieces map[string]bool
	bytes  int64
}

// keptHas says what the store has, without reading it.
type keptHas interface {
	HasTip(id string) (bool, error)
	HasPiece(sha string) (bool, error)
}

// keptStore is a store keptOf reads from.
type keptStore interface {
	keptHas
	Tip(id, sha string) ([]byte, error)
	Piece(sha string) ([]byte, error)
}

// store is the session's provider store: on a snapshot, only what its
// frozen manifest lists.
func (c *Conversation) store() keptStore {
	if c.snap != nil {
		return snapshotStore{root: c.zone.Root(), session: c.Session, listed: c.snap.Store, tips: c.tips}
	}
	return c.zone.BodyStore(c.Session)
}

// keptWanted reads a skeleton for what the store keeps of it.
func keptWanted(skeleton []byte, store keptHas) (keptWant, error) {
	want := keptWant{bodies: map[string]string{}, pieces: map[string]bool{}}
	r, err := sessiondata.NewReader(bytes.NewReader(skeleton))
	if err != nil {
		return want, err
	}
	for {
		rec, err := r.Next()
		if errors.Is(err, io.EOF) {
			return want, nil
		}
		if err != nil {
			return want, err
		}
		if m, err := providerbody.ManifestOf(rec); err == nil {
			if _, seen := want.bodies[rec.ID]; !seen {
				has, err := store.HasTip(rec.ID)
				if err != nil {
					return want, err
				}
				if has {
					want.bodies[rec.ID] = m.SHA256
					want.bytes += int64(m.Bytes)
				}
			}
		}
		for _, p := range rec.Parts {
			if p.Kind != sessiondata.PartData || p.State != model.ContentRemoved || p.SHA256 == "" || want.pieces[p.SHA256] {
				continue
			}
			has, err := store.HasPiece(p.SHA256)
			if err != nil {
				return want, err
			}
			if has {
				want.pieces[p.SHA256] = true
				want.bytes += int64(p.Bytes)
			}
		}
	}
}

// keptOf reads what the session's store keeps of what a skeleton wants: the
// body of each record kept as a chain tip, by its id, and each removed piece a
// later body cites, by its digest, each base64 and checked by the store
// against its digest. What the store does not keep is left out; a stored file
// that does not read is this server's problem. A snapshot's store keeps what
// its manifest lists, so a listed file that went is damage, never left out.
func (c *Conversation) keptOf(want keptWant) (map[string]map[string]string, error) {
	store := c.store()
	bodies, pieces := map[string]string{}, map[string]string{}
	keep := func(into map[string]string, key string, b []byte, err error) error {
		if errors.Is(err, fs.ErrNotExist) && c.snap == nil {
			return nil
		}
		if err != nil {
			return err
		}
		into[key] = base64.StdEncoding.EncodeToString(b)
		return nil
	}
	for id, sha := range want.bodies {
		b, err := store.Tip(id, sha)
		if err := keep(bodies, id, b, err); err != nil {
			return nil, err
		}
	}
	for sha := range want.pieces {
		b, err := store.Piece(sha)
		if err := keep(pieces, sha, b, err); err != nil {
			return nil, err
		}
	}
	kept := map[string]map[string]string{}
	if len(bodies) > 0 {
		kept["bodies"] = bodies
	}
	if len(pieces) > 0 {
		kept["pieces"] = pieces
	}
	return kept, nil
}

// errNoHeader says a landed file's header does not read, so what kind of file
// it is cannot be known.
var errNoHeader = errors.New("the file's header does not read")

// readProviderBody reads a landed file whole when its header says it is a
// provider body, and only its header otherwise, with the kind the header
// names. A header that does not read is errNoHeader, so a file whose kind is
// not known is never served: the files endpoint serves provider bodies and
// nothing else.
//
// A skeleton is read through its compression, so what is served is Session
// Data either way.
func readProviderBody(path string) ([]byte, sessiondata.Kind, error) {
	f, err := sessiondata.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	// What the header read takes from the file is kept, so a body is read
	// once, through the compression of a skeleton too.
	var head bytes.Buffer
	r, err := sessiondata.NewReader(io.TeeReader(f, &head))
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", errNoHeader, err)
	}
	kind := r.Header().Kind
	if kind != sessiondata.KindProviderBody {
		return nil, kind, nil
	}
	rest, err := io.ReadAll(f)
	return append(head.Bytes(), rest...), kind, err
}

// Record reads one landed record by its address, withheld as the record
// endpoint withholds it. A provider body is refused to a reader that
// withholds anything, since its request carries what is withheld again.
func (c *Conversation) Record(seq, row uint64, hide []string) (*sessiondata.Record, error) {
	if err := sessiondata.CheckWithholdable(hide); err != nil {
		return nil, fmt.Errorf("view: hide: %w", err)
	}
	rec, kind, err := c.record(seq, row)
	if err != nil {
		return nil, err
	}
	if kind == sessiondata.KindProviderBody && len(hide) > 0 {
		return nil, errBodiesWithheld(hide)
	}
	withholdRecord(rec, hiddenSet(hide))
	return rec, nil
}

// record reads one landed record whole, with the kind of the file it landed
// in.
//
// Nothing is cached: a record is read when a reader asks to see it, which is
// the only time its bytes are wanted. The landed file is found by its sequence,
// which is unique across every stream in a session.
func (c *Conversation) record(seq, row uint64) (*sessiondata.Record, sessiondata.Kind, error) {
	if c.snap != nil {
		return c.snapshotRecord(seq, row)
	}
	path, err := c.landedPath(seq)
	if err != nil {
		return nil, "", err
	}
	f, err := sessiondata.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		// A removal deleted the landed file after its path was found: its
		// skeleton has its place now.
		if path, err = c.rescan(seq); err == nil {
			f, err = sessiondata.Open(path)
		}
	}
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	r, err := sessiondata.NewReader(f)
	if err != nil {
		return nil, "", err
	}
	kind := r.Header().Kind
	for i := uint64(1); ; i++ {
		rec, rerr := r.Next()
		if errors.Is(rerr, io.EOF) {
			return nil, "", fmt.Errorf("view: no row %d in sequence %d", row, seq)
		}
		if rerr != nil {
			return nil, "", rerr
		}
		if i == row {
			return rec, kind, nil
		}
	}
}

// Holds says whether the conversation's files include one with sequence
// seq. On a snapshot it is the frozen inventory, and nothing is read.
func (c *Conversation) Holds(seq uint64) bool {
	c.pathsMu.Lock()
	defer c.pathsMu.Unlock()
	_, ok := c.paths[seq]
	return ok
}

// snapshotRecord reads one record of a snapshot, its file whole. A sequence
// or a row the evidence does not hold is ErrNoRecord: the question named
// something that is not there. A file that does not read whole is
// ErrEvidence.
func (c *Conversation) snapshotRecord(seq, row uint64) (*sessiondata.Record, sessiondata.Kind, error) {
	path, ok := c.paths[seq]
	if !ok {
		return nil, "", fmt.Errorf("%w: no landed file with sequence %d", ErrNoRecord, seq)
	}
	w, err := c.readSnapshot(seq, path)
	if err != nil {
		return nil, "", err
	}
	if row == 0 || row > uint64(len(w.recs)) {
		return nil, "", fmt.Errorf("%w: no row %d in sequence %d", ErrNoRecord, row, seq)
	}
	return w.recs[row-1], w.hdr.Kind, nil
}

// scanPaths maps every landed sequence of the session to its file.
//
// The sequence is monotonic across every stream and run in a session, so it
// identifies a file on its own - which stream it belongs to does not have to be
// known, and must not be assumed.
//
// Only the directories landed files are written to are listed, as
// storage.LandedFiles lists them, one level each: a judge's work directory,
// where an evaluator writes what it likes, could otherwise lend the page a
// file with a landed name. A removed file is found by its skeleton, which
// keeps its sequence; while a removal is in progress both are there, and the
// landed file is read.
func (c *Conversation) scanPaths() map[uint64]string {
	out := map[uint64]string{}
	files, err := storage.LandedFiles(c.zone, c.Session)
	if err != nil {
		return out
	}
	for _, lf := range files {
		// A landed file is written once and left read-only, so it is always
		// a regular file. Anything else carrying a landed name is not one: a
		// symlink in a root from somewhere else would otherwise be read and
		// served as though it were landed data, whatever it pointed at.
		if info, err := os.Lstat(lf.Path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		out[lf.Seq] = lf.Path
	}
	return out
}

// rescan finds a sequence's file again at once, for a path that was found
// and is gone: a removal replaced the landed file with its skeleton.
func (c *Conversation) rescan(seq uint64) (string, error) {
	if c.snap != nil {
		return "", fmt.Errorf("%w: no landed file with sequence %d", ErrNoRecord, seq)
	}
	c.pathsMu.Lock()
	defer c.pathsMu.Unlock()
	c.pathsScan = time.Now()
	c.paths = c.scanPaths()
	if p, ok := c.paths[seq]; ok {
		return p, nil
	}
	return "", fmt.Errorf("view: no landed file with sequence %d", seq)
}

// landedPath finds the landed file carrying a sequence.
func (c *Conversation) landedPath(seq uint64) (string, error) {
	c.pathsMu.Lock()
	defer c.pathsMu.Unlock()
	if p, ok := c.paths[seq]; ok {
		return p, nil
	}
	// Not in the map. Either the sequence does not exist, or it landed after
	// this conversation was loaded, so look again before giving up.
	//
	// A sequence that does not exist would otherwise walk the whole session
	// directory on every request asking for it, so a rescan is allowed at most
	// once a second. Nothing is lost by waiting: a file that just landed is
	// found on the next attempt.
	if c.snap == nil && time.Since(c.pathsScan) > time.Second {
		c.pathsScan = time.Now()
		c.paths = c.scanPaths()
		if p, ok := c.paths[seq]; ok {
			return p, nil
		}
	}
	return "", fmt.Errorf("view: no landed file with sequence %d", seq)
}
