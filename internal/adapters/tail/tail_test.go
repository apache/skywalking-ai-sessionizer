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

package tail_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/tail"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
)

func asConflict(err error, target **tail.ConflictError) bool { return errors.As(err, target) }
func isSourceGone(err error) bool                            { return errors.Is(err, tail.ErrSourceGone) }

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTailStopsAtLastCompleteLine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	// The third line has no terminating newline: it is an in-flight write and
	// must not be consumed, or we land a record the writer has not finished.
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n{\"a\":3")

	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Lines) != 2 {
		t.Fatalf("got %d lines, want 2 (partial tail must be left behind)", len(ch.Lines))
	}
	if ch.NewOrd != 2 {
		t.Errorf("NewOrd = %d, want 2", ch.NewOrd)
	}
	// Two 8-byte lines consumed; the 6-byte partial third line is left behind.
	if ch.NewOffset != 16 {
		t.Errorf("NewOffset = %d, want 16", ch.NewOffset)
	}
}

func TestTailResumesAndNumbersFromCursor(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")

	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	applyChunk(t, cur, p, ch)

	// Append two more lines; ord must continue from the cursor, not restart.
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n{\"a\":3}\n{\"a\":4}\n")
	ch2, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch2.Lines) != 2 {
		t.Fatalf("got %d lines, want 2 (only the new tail)", len(ch2.Lines))
	}
	if ch2.Lines[0].Ord != 3 || ch2.Lines[1].Ord != 4 {
		t.Errorf("ords = %d,%d; want 3,4 - ord must continue from the cursor",
			ch2.Lines[0].Ord, ch2.Lines[1].Ord)
	}
}

func TestTailDetectsTruncation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	applyChunk(t, cur, p, ch)

	writeFile(t, p, "{\"a\":1}\n") // shorter than the cursor offset
	if _, err := tail.Append(p, cur, 1<<20); err == nil {
		t.Fatal("expected a conflict on truncation, got nil")
	}
}

func TestTailDetectsRewriteBehindCursor(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	applyChunk(t, cur, p, ch)

	// Same length, different content behind the cursor, plus new data.
	writeFile(t, p, "{\"a\":9}\n{\"a\":8}\n{\"a\":3}\n")
	_, err = tail.Append(p, cur, 1<<20)
	if err == nil {
		t.Fatal("expected a conflict on rewrite behind the cursor, got nil")
	}
	var ce *tail.ConflictError
	if !asConflict(err, &ce) {
		t.Fatalf("expected ConflictError, got %T: %v", err, err)
	}
}

func TestTailSourceGone(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "gone.jsonl")
	cur := storage.NewCursor(storage.CursorAppend, "gone.jsonl")
	_, err := tail.Append(p, cur, 1<<20)
	if err == nil {
		t.Fatal("expected ErrSourceGone")
	}
	// Pruning is normal - Claude Code deletes transcripts - so this must be a
	// distinguishable state, not a generic failure.
	if !isSourceGone(err) {
		t.Fatalf("expected ErrSourceGone, got %v", err)
	}
}

func TestTailNoProgressWhenUnchanged(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n")
	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	applyChunk(t, cur, p, ch)

	ch2, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch2.Lines) != 0 {
		t.Errorf("got %d lines from an unchanged source, want 0", len(ch2.Lines))
	}
}

func applyChunk(t *testing.T, cur *storage.Cursor, path string, ch *tail.Chunk) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := tail.DigestAt(path, int64(ch.NewOffset))
	if err != nil {
		t.Fatal(err)
	}
	cur.Offset, cur.Ord, cur.LastUUID, cur.TailSHA256 = ch.NewOffset, ch.NewOrd, ch.LastUUID, d
	cur.Size, cur.MTime = fi.Size(), fi.ModTime().Unix()
}

// replaceFile writes body to a new file and renames it over path, so the path
// keeps its name and gets a new inode. This is what a bind mount, a restored
// backup or a copied source tree look like to the cursor.
func replaceFile(t *testing.T, path, body string) {
	t.Helper()
	tmp := path + ".new"
	writeFile(t, tmp, body)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// tailThenRemember tails a fresh source and records everything the collector
// would, including the identity, which applyChunk alone does not.
func tailThenRemember(t *testing.T, p string) *storage.Cursor {
	t.Helper()
	cur := storage.NewCursor(storage.CursorAppend, filepath.Base(p))
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	applyChunk(t, cur, p, ch)
	cur.Dev, cur.Ino = ch.Dev, ch.Ino
	if cur.Ino == 0 {
		t.Skip("no inode on this platform")
	}
	return cur
}

func TestTailAcceptsSameBytesUnderNewInode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := tailThenRemember(t, p)

	// The same bytes, then more, under a new inode.
	replaceFile(t, p, "{\"a\":1}\n{\"a\":2}\n{\"a\":3}\n")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatalf("same bytes under a new inode must not conflict: %v", err)
	}
	if len(ch.Lines) != 1 || ch.Lines[0].Ord != 3 {
		t.Fatalf("got %d lines, want only the new third line", len(ch.Lines))
	}
	if !ch.Moved || ch.Ino == cur.Ino {
		t.Fatalf("chunk must report the new identity: moved=%v ino=%d old=%d", ch.Moved, ch.Ino, cur.Ino)
	}
}

func TestTailReportsNewInodeWhenNothingIsNew(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := tailThenRemember(t, p)

	replaceFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	ch, err := tail.Append(p, cur, 1<<20)
	if err != nil {
		t.Fatalf("an identical copy must not conflict: %v", err)
	}
	if len(ch.Lines) != 0 || !ch.Moved || ch.Ino == cur.Ino {
		t.Fatalf("want no lines and the new identity, got lines=%d moved=%v", len(ch.Lines), ch.Moved)
	}
}

func TestTailRejectsDifferentBytesUnderNewInode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := tailThenRemember(t, p)

	// Same length behind the cursor, different bytes: a real replacement.
	replaceFile(t, p, "{\"a\":9}\n{\"a\":8}\n{\"a\":3}\n")
	_, err := tail.Append(p, cur, 1<<20)
	var ce *tail.ConflictError
	if !asConflict(err, &ce) {
		t.Fatalf("expected ConflictError, got %T: %v", err, err)
	}
}

func TestTailConflictsOnNewInodeWithoutTailDigest(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	writeFile(t, p, "{\"a\":1}\n{\"a\":2}\n")
	cur := tailThenRemember(t, p)
	cur.TailSHA256 = "" // an old cursor that never recorded one

	replaceFile(t, p, "{\"a\":1}\n{\"a\":2}\n{\"a\":3}\n")
	_, err := tail.Append(p, cur, 1<<20)
	var ce *tail.ConflictError
	if !asConflict(err, &ce) {
		t.Fatalf("without a digest the bytes cannot be checked, so this must conflict; got %T: %v", err, err)
	}
}

// TestTailTakesOneLongLine covers a line longer than the budget: the reader
// takes that one line alone and leaves the rest for the next read. A long
// line still being written is not taken at all. TestOversizedLineLandsAlone
// in the claudecode tests covers how the collector lands it.
func TestTailTakesOneLongLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	long := strings.Repeat("x", 5000)
	writeFile(t, p, long+"\nafter one\nafter two\n"+long)
	cur := storage.NewCursor(storage.CursorAppend, "s.jsonl")
	ch, err := tail.Append(p, cur, 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Lines) != 1 || len(ch.Lines[0].Bytes) != 5000 || !ch.More || ch.NewOffset != 5001 {
		t.Fatalf("took %d line(s) to offset %d, more %v; want the one long line to 5001 with more to come", len(ch.Lines), ch.NewOffset, ch.More)
	}
	cur.Offset, cur.Ord = ch.NewOffset, ch.NewOrd
	ch, err = tail.Append(p, cur, 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Lines) != 2 || string(ch.Lines[1].Bytes) != "after two" {
		t.Fatalf("took %d line(s), want the two short ones", len(ch.Lines))
	}
	cur.Offset, cur.Ord = ch.NewOffset, ch.NewOrd
	ch, err = tail.Append(p, cur, 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Lines) != 0 || ch.NewOffset != cur.Offset {
		t.Fatalf("took %d line(s) of a long line still being written", len(ch.Lines))
	}
}
