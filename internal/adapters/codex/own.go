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
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// Where a session worked, against the storage root.
const (
	OriginOutside = "outside"
	OriginInside  = "inside"
	OriginUnknown = "unknown"
)

// originOf says whether a session that started in cwd worked inside the
// storage root, root already resolved.
//
// codex, run as a judge evaluator, works in a stage directory under the root.
// It is told to keep no session, and this is the second wall: a session that
// was kept all the same would be collected as a conversation of its own, a
// judge's reading of a conversation. So no setting collects a session whose
// first thread started inside the root.
//
// A session whose header names no directory is outside. So is a path that is
// not absolute on this machine, such as
// one a session recorded on another system: the evaluator works in a stage
// directory, which is absolute here. A path that cannot be resolved makes the
// answer unknown, never outside.
//
// The path is read by this machine's own rules, as Codex wrote it here. A
// backslash is part of a name on Unix. Read as a separator there, a root
// whose name holds one named another directory, and a session inside the
// root was collected.
func originOf(cwd, root string) string {
	if cwd == "" || !filepath.IsAbs(filepath.Clean(cwd)) {
		return OriginOutside
	}
	p, ok := resolve(cwd)
	switch {
	case !ok:
		return OriginUnknown
	case within(root, p):
		return OriginInside
	}
	return OriginOutside
}

// resolve gives the path a directory names once its links are followed. The
// directory need not exist any more: a judge's stage directory goes with its
// session when the session is retired, and Codex keeps the header that names
// it. So the longest ancestor that exists is resolved, links followed, and
// the rest is put back as written. A link that does not resolve, or an
// ancestor that cannot be read, is no answer.
func resolve(dir string) (string, bool) {
	p := filepath.Clean(dir)
	rest := ""
	for cur := p; ; {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", false
			}
			return filepath.Join(resolved, rest), true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// within says whether p is root or lies beneath it, by whole components, so
// /work/data does not hold /work/data-project. On macOS and Windows, whose
// filesystems usually ignore case, letters are compared without it: a
// session left out wrongly is a smaller harm than an evaluator's collected.
func within(root, p string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		root, p = strings.ToLower(root), strings.ToLower(p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ownRoot is the storage root, resolved: it exists once a command that
// collects has made it, before any collector runs.
func ownRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// LandedOrigin says, for a session this adapter landed, whether it worked
// inside the storage root, from the header its main stream landed first: the
// session's source may be gone, and what landed is the record of it. asz
// server asks it before judging a conversation, so a judge evaluator's
// session collected before the guard is never judged.
//
// A session with no main stream, one whose first landed file a skeleton
// replaced, and one whose first record is not its own header are unknown.
func LandedOrigin(z *storage.Zone, session string) (string, error) {
	files, err := storage.LandedFiles(z, session)
	if err != nil {
		return OriginUnknown, err
	}
	var first *storage.LandedFile
	for i := range files {
		// The main stream also holds the files of the session's name.
		f := &files[i]
		if f.Stream == storage.StreamMain && strings.HasPrefix(filepath.Base(f.Path), cursorPrefix+"-") &&
			(first == nil || f.Seq < first.Seq) {
			first = f
		}
	}
	if first == nil || first.Skeleton {
		return OriginUnknown, nil
	}
	in, err := os.Open(first.Path)
	if err != nil {
		return OriginUnknown, err
	}
	defer in.Close()
	r, err := sessiondata.NewReader(in)
	if err != nil {
		return OriginUnknown, err
	}
	rec, err := r.Next()
	if errors.Is(err, io.EOF) {
		return OriginUnknown, nil
	}
	if err != nil {
		return OriginUnknown, err
	}
	var h struct {
		ID  string `json:"id"`
		Cwd string `json:"cwd"`
	}
	if len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartData ||
		json.Unmarshal(rec.Parts[0].Data, &h) != nil || h.ID != session {
		return OriginUnknown, nil
	}
	root, err := ownRoot(z.Root())
	if err != nil {
		return OriginUnknown, err
	}
	return originOf(h.Cwd, root), nil
}
