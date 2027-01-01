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
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
)

// realRoot is a storage root with its links followed, as a header written by
// a process working there names it.
func realRoot(t *testing.T) (string, *storage.Zone) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root, storage.NewZone(root)
}

// A session that started inside the storage root is a judge evaluator's. No
// pass collects it, whatever the filter, and the pass counts it. A session
// beside it is collected as ever.
func TestCollectLeavesOutASessionThatStartedInsideTheRoot(t *testing.T) {
	src := t.TempDir()
	root, zone := realRoot(t)
	// The stage directory is gone, as after a judge's run: the header still
	// names it.
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user",
		Cwd: filepath.Join(root, "_judge", "runs", "r1", "stage")}).add(2)
	newThread(t, src, rollout("2026/12/01", otherID), meta{ID: otherID, SessionID: otherID, Origin: "user", Cwd: "/w/project"}).add(2)

	st := collect(t, src, zone, 0)
	if st.Sessions != 1 || st.Skipped.Own != 1 || st.Skipped.Unresolved != 0 || len(st.Errors) != 0 {
		t.Fatalf("sessions=%d skipped=%+v errors=%v", st.Sessions, st.Skipped, st.Errors)
	}
	if _, err := os.Stat(zone.SessionDir(rootID)); !os.IsNotExist(err) {
		t.Fatalf("the evaluator's session has a directory in the root: %v", err)
	}
	mustVerify(t, zone, otherID, 3)
	if st.Outcomes.Left[rootID] != true {
		t.Fatalf("the session left out is not marked as left: %+v", st.Outcomes)
	}
}

// The root is reached through a link as well as by its own name, and on a
// filesystem that ignores case, in any case. A directory that only begins as
// the root does is outside it.
func TestCollectFollowsLinksToTheRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	src := t.TempDir()
	root, zone := realRoot(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: filepath.Join(link, "stage")}).add(1)
	newThread(t, src, rollout("2026/12/01", otherID), meta{ID: otherID, SessionID: otherID, Origin: "user", Cwd: root + "-project"}).add(1)

	st := collect(t, src, zone, 0)
	if st.Sessions != 1 || st.Skipped.Own != 1 {
		t.Fatalf("sessions=%d skipped=%+v", st.Sessions, st.Skipped)
	}
	mustVerify(t, zone, otherID, 2)
}

// A backslash is part of a name on Unix. A storage root whose name holds
// one is still the root: a session that started inside it is left out. Read
// with the backslash as a separator, the header named another directory,
// and the evaluator's session was collected.
func TestCollectLeavesOutASessionInsideARootNamedWithABackslash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a backslash separates names on Windows")
	}
	src := t.TempDir()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, `asz\root`)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	zone := storage.NewZone(root)
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user",
		Cwd: filepath.Join(root, "_judge", "runs", "r1", "stage")}).add(1)
	newThread(t, src, rollout("2026/12/01", otherID), meta{ID: otherID, SessionID: otherID, Origin: "user",
		Cwd: filepath.Join(base, "asz", "root", "stage")}).add(1)

	st := collect(t, src, zone, 0)
	if st.Sessions != 1 || st.Skipped.Own != 1 || st.Skipped.Unresolved != 0 {
		t.Fatalf("sessions=%d skipped=%+v", st.Sessions, st.Skipped)
	}
	mustVerify(t, zone, otherID, 2)
}

// A directory that cannot be resolved is not known to be outside. Its session
// is left for the next pass, never collected on a guess.
func TestCollectWaitsOnADirectoryItCannotResolve(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	src := t.TempDir()
	_, zone := realRoot(t)
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: filepath.Join(loop, "x")}).add(1)

	st := collect(t, src, zone, 0)
	if st.Sessions != 0 || st.Skipped.Unresolved != 1 || st.Skipped.Own != 0 {
		t.Fatalf("sessions=%d skipped=%+v", st.Sessions, st.Skipped)
	}
}

// A session whose header names no directory, and one whose directory is no
// absolute path here, are outside: an evaluator works in a stage directory,
// which is one.
func TestCollectTakesASessionWithNoDirectoryHere(t *testing.T) {
	src := t.TempDir()
	_, zone := realRoot(t)
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user"}).add(1)
	newThread(t, src, rollout("2026/12/01", otherID), meta{ID: otherID, SessionID: otherID, Origin: "user", Cwd: `relative\path`}).add(1)

	if st := collect(t, src, zone, 0); st.Sessions != 2 || st.Skipped.Total() != 0 {
		t.Fatalf("sessions=%d skipped=%+v", st.Sessions, st.Skipped)
	}
}

// asz server asks where a landed session worked before it judges it. The
// answer is read from what landed, with its links followed as they are now.
func TestLandedOrigin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	src := t.TempDir()
	root, zone := realRoot(t)
	elsewhere := t.TempDir()
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Symlink(elsewhere, moved); err != nil {
		t.Fatal(err)
	}
	newThread(t, src, rollout("2026/12/01", rootID), meta{ID: rootID, SessionID: rootID, Origin: "user", Cwd: "/w/project"}).add(1)
	newThread(t, src, rollout("2026/12/01", otherID), meta{ID: otherID, SessionID: otherID, Origin: "user", Cwd: filepath.Join(moved, "stage")}).add(1)
	if st := collect(t, src, zone, 0); st.Sessions != 2 {
		t.Fatalf("sessions=%d skipped=%+v", st.Sessions, st.Skipped)
	}

	want := func(session, origin string) {
		t.Helper()
		if got, err := codex.LandedOrigin(zone, session); err != nil || got != origin {
			t.Errorf("LandedOrigin(%s) = %q, %v, want %q", session, got, err, origin)
		}
	}
	want(rootID, codex.OriginOutside)
	want(otherID, codex.OriginOutside)
	// A session that never landed has nothing to read.
	want(nestedID, codex.OriginUnknown)

	// The directory a landed header names now leads into the root.
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, moved); err != nil {
		t.Fatal(err)
	}
	want(otherID, codex.OriginInside)
}
