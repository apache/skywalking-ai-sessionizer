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
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/apache/skywalking-ai-sessionizer/pkg/changes"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// fileChange is what a FileChange item says about one file, under the names
// Codex's patch tool gives them. Content is the whole file: what was written
// for a file added, and what was there for a file deleted (apply-patch,
// openai/codex c38deaad). A file updated holds a unified diff and no content.
type fileChange struct {
	Type    string          `json:"type"`
	Content *string         `json:"content"`
	Diff    *string         `json:"unified_diff"`
	MovedTo json.RawMessage `json:"move_path"`
}

// The words Codex gives for what happened to a file.
const (
	fileAdded   = "add"
	fileDeleted = "delete"
	fileUpdated = "update"
)

// nativeChanges derives a changes/1 record from the files a nested FileChange
// names, so a view shows them as it shows any tool's changes.
//
// It travels as a data part beside the result, which keeps the item as it
// came. Nothing is inferred: the paths, the content and the diff are Codex's
// own claims, copied into the model's shape. Measured on 337 items of 642
// files: 490 files, 323 updated, 155 added and 12 deleted, each path absolute.
//
// The record is all of an item or none of it. A file whose shape this dialect
// has not measured, such as one moved, leaves the item with no record: a
// record of some of a call's files would read as all of them.
//
// Codex does not say what a file added replaced, or what a file updated held
// before and after. A file added reads as created, and the two sides of a
// file updated are present with a size and a digest that stay unknown.
func nativeChanges(src Source, it *shownItem, at string) (sessiondata.Part, bool) {
	var files map[string]fileChange
	if json.Unmarshal(it.Changes, &files) != nil || len(files) == 0 {
		return sessiondata.Part{}, false
	}
	// A JSON object has no order a reader can rely on. Paths in order give
	// the same record from the same item.
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	r := &changes.Record{
		Schema: changes.Schema, ID: it.ID, CapturedBy: changes.CapturedByCodex, Session: src.Session, Stream: src.Stream,
		Tool: it.ID, ToolName: it.Type, Time: at, Basis: changes.BasisRuntimeReported,
		ChangedFiles: changes.Int(len(paths)),
	}
	for _, path := range paths {
		fc, ok := changeOf(path, files[path])
		if !ok {
			return sessiondata.Part{}, false
		}
		r.Changes = append(r.Changes, fc)
	}
	if r.Validate() != nil {
		return sessiondata.Part{}, false
	}
	data, err := r.Marshal()
	if err != nil {
		return sessiondata.Part{}, false
	}
	return sessiondata.Part{Kind: sessiondata.PartData, Data: json.RawMessage(data),
		State: model.ContentAvailable, Bytes: len(data)}, true
}

// changeOf is one file's change in the model's shape, and false for a shape
// this dialect has not measured.
func changeOf(path string, f fileChange) (changes.FileChange, bool) {
	fc := changes.FileChange{Path: path, Diff: changes.DiffAvailable}
	var add, del int
	switch {
	case f.Type == fileAdded && f.Content != nil:
		fc.Operation = changes.OpCreate
		fc.After = changes.EndpointOf([]byte(*f.Content), true)
		fc.Hunks, add, del, fc.Diff = whole(nil, []byte(*f.Content))
	case f.Type == fileDeleted && f.Content != nil:
		fc.Operation = changes.OpDelete
		fc.Before = changes.EndpointOf([]byte(*f.Content), true)
		fc.Hunks, add, del, fc.Diff = whole([]byte(*f.Content), nil)
	case f.Type == fileUpdated && f.Diff != nil && !sessiondata.HoldsValue(f.MovedTo):
		var ok bool
		if fc.Hunks, add, del, ok = hunksOf(*f.Diff); !ok {
			return fc, false
		}
		fc.Operation = changes.OpModify
		fc.Before, fc.After = changes.Endpoint{Present: true}, changes.Endpoint{Present: true}
	default:
		return fc, false
	}
	if fc.Diff == changes.DiffAvailable {
		fc.Additions, fc.Deletions = changes.Int(add), changes.Int(del)
	}
	return fc, true
}

// whole is the diff of a file that was written or removed whole: every line
// of it, added or removed. A file that is not text has none, and says so.
func whole(before, after []byte) (hunks []changes.Hunk, add, del int, diff string) {
	if !changes.IsText(before) || !changes.IsText(after) {
		return nil, 0, 0, changes.DiffBinary
	}
	hunks, add, del, ok := changes.Diff(changes.SplitLines(before), changes.SplitLines(after))
	if !ok {
		return nil, 0, 0, changes.DiffTooLarge
	}
	return hunks, add, del, changes.DiffAvailable
}

// hunkHeader is the line that starts a hunk of the unified diff Codex
// records: where it starts on each side, and how many lines when not one.
// All 766 measured are of this form, with nothing after the second "@@".
var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@$`)

// hunksOf reads the unified diff Codex records for a file it updated, and
// reports false for one it cannot read whole.
//
// The diff has no file header and ends with a newline: all 323 measured start
// with a hunk's header. A line that starts with "---" is a removed line that
// starts with two hyphens, 3 measured, so a line is read by its first
// character and never as a header. Every measured line starts with "+", "-"
// or a space, and every hunk holds the lines its header counts. A diff that
// does not, or that holds the line git writes for a missing last newline,
// was not measured and is not read.
func hunksOf(diff string) (hunks []changes.Hunk, add, del int, ok bool) {
	body, ended := strings.CutSuffix(diff, "\n")
	if !ended || body == "" {
		return nil, 0, 0, false
	}
	var h *changes.Hunk
	var oldSeen, newSeen int
	closed := func() bool { return h == nil || oldSeen == h.OldLines && newSeen == h.NewLines }
	for _, line := range strings.Split(body, "\n") {
		if m := hunkHeader.FindStringSubmatch(line); m != nil && closed() {
			hunks = append(hunks, changes.Hunk{OldStart: number(m[1], 0), OldLines: number(m[2], 1),
				NewStart: number(m[3], 0), NewLines: number(m[4], 1)})
			h, oldSeen, newSeen = &hunks[len(hunks)-1], 0, 0
			continue
		}
		if h == nil || line == "" {
			return nil, 0, 0, false
		}
		switch line[0] {
		case '+':
			add, newSeen = add+1, newSeen+1
		case '-':
			del, oldSeen = del+1, oldSeen+1
		case ' ':
			oldSeen, newSeen = oldSeen+1, newSeen+1
		default:
			return nil, 0, 0, false
		}
		h.Lines = append(h.Lines, line)
	}
	if !closed() {
		return nil, 0, 0, false
	}
	return hunks, add, del, true
}

// number reads a count of a hunk's header, or absent when the header leaves
// it out. The pattern admits digits only, so only a number too large fails,
// and it reads as one no hunk can hold.
func number(s string, absent int) int {
	if s == "" {
		return absent
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}
