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
	"io"
	"os"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/tail"
)

// startedThreads names the threads a thread started, by their agent's path,
// for the lines of one window of its file.
//
// A note one agent sent another names its author by path and holds no thread
// id. What says which thread a path is lies in the file of the thread that
// started it: the notice that the thread was started, and the notice that it
// ended, each hold the path and the thread's id. So a note is joined from the
// file it lies in alone.
//
// The headers of the session's other files hold the same paths, and the note
// was joined from those before. A file was then needed that may not be there.
// The started thread's file can appear a pass after its answer was read, and
// Codex compresses a file after seven days. The answer had landed by then as
// material put into the context, a landed record is never written again, and
// so it was never joined.
//
// Measured on Codex 0.180, 6 answers in 3 sessions: both notices of the
// author's path lie before the answer, in the same file.
//
// A window is read from where the cursor stands, so the notices can lie
// before it. The lines before the window are read again when the window holds
// a note, and only then: 12 notes in 24 measured files.
func startedThreads(src Source, lines []tail.Line) (map[string]string, error) {
	var names startedNames
	wanted := false
	for _, ln := range lines {
		names.read(src, ln.Ord, ln.Bytes)
		wanted = wanted || isNote(ln.Bytes)
	}
	if wanted && len(lines) > 0 && lines[0].Off > 0 {
		if err := names.readBefore(src, int64(lines[0].Off)); err != nil {
			return nil, err
		}
	}
	return names.unique(), nil
}

// startedNames collects which thread each path names.
type startedNames struct {
	threads map[string]string
	shared  map[string]bool
}

// noticeMark is in every line that holds the notice of a started thread. A
// line is decoded only when it holds the mark: a line can be megabytes long,
// and almost none is such a notice.
var (
	noticeMark = []byte(`"` + startItem + `"`)
	noteMark   = []byte(`"` + noteItem + `"`)
)

// read takes the path and the thread from a line that is a notice of a thread
// this one started. It reads the lines Convert reads as such a notice: a line
// Codex copied from another thread names what that thread started.
func (n *startedNames) read(src Source, ord uint64, line []byte) {
	if !bytes.Contains(line, noticeMark) || src.copied(ord) {
		return
	}
	var env envelope
	var p payload
	var it shownItem
	if json.Unmarshal(line, &env) != nil || env.Type != "event_msg" ||
		json.Unmarshal(env.Payload, &p) != nil || p.Type != "item_completed" || elsewhere(src, &p) ||
		json.Unmarshal(p.Item, &it) != nil {
		return
	}
	if it.Type != startItem || it.Agent == "" || it.Thread == "" || (it.Kind != startKind && it.Kind != endKind) {
		return
	}
	if n.threads == nil {
		n.threads, n.shared = map[string]string{}, map[string]bool{}
	}
	if was, taken := n.threads[it.Agent]; taken && was != it.Thread {
		n.shared[it.Agent] = true
		return
	}
	n.threads[it.Agent] = it.Thread
}

// readBefore reads the lines of the thread's file that end before an offset.
func (n *startedNames) readBefore(src Source, before int64) error {
	f, err := os.Open(src.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, before))
	for ord := uint64(1); ; ord++ {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		n.read(src, ord, line)
	}
}

// unique gives the paths that name one thread. Codex refused to start an
// agent under a path that was taken, measured once. Were one path to name two
// threads all the same, a note with that path would say neither.
func (n *startedNames) unique() map[string]string {
	for path := range n.shared {
		delete(n.threads, path)
	}
	if len(n.threads) == 0 {
		return nil
	}
	return n.threads
}

// isNote reports whether a line is a note one agent sent another.
func isNote(line []byte) bool {
	if !bytes.Contains(line, noteMark) {
		return false
	}
	var env envelope
	var p payload
	return json.Unmarshal(line, &env) == nil && env.Type == "response_item" &&
		json.Unmarshal(env.Payload, &p) == nil && p.Type == noteItem
}
