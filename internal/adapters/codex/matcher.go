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
	"path"
	"strings"
)

// Matcher decides which sessions to collect, by the directory a session
// worked in.
//
// Codex files a thread by the day it started, so where a file lies says
// nothing a pattern could match. The working directory is in the header of
// the thread a person started, and it is what is matched.
type Matcher struct {
	include []pattern
	exclude []pattern
}

// pattern is one compiled entry. subtree records a trailing "/**".
type pattern struct {
	base    string
	subtree bool
}

// NewMatcher compiles include and exclude patterns. An entry ending in "/**"
// matches that path and everything beneath it. Any other entry is a glob over
// the whole path.
func NewMatcher(include, exclude []string) *Matcher {
	return &Matcher{include: compile(include), exclude: compile(exclude)}
}

func compile(pats []string) []pattern {
	out := make([]pattern, 0, len(pats))
	for _, p := range pats {
		p = slashed(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		base, subtree := strings.CutSuffix(p, "/**")
		out = append(out, pattern{base: base, subtree: subtree})
	}
	return out
}

// Match reports whether a session should be collected.
//
// A session whose header names no working directory is excluded by nothing,
// and is included only when no include pattern is set. All 164 measured
// headers of a thread a person started name one.
func (m *Matcher) Match(s Session) bool {
	if m == nil {
		return true
	}
	if s.Cwd == "" {
		return len(m.include) == 0
	}
	dir := slashed(s.Cwd)
	if matchAny(m.exclude, dir) {
		return false
	}
	return len(m.include) == 0 || matchAny(m.include, dir)
}

// slashed spells a path with forward slashes, whatever the host. Both sides
// of a match need it: a pattern is written by hand in either spelling, and a
// thread written on Windows keeps its backslashes when it is read elsewhere.
func slashed(p string) string {
	return strings.ReplaceAll(p, `\`, "/")
}

func matchAny(pats []pattern, dir string) bool {
	for _, p := range pats {
		if p.match(dir) {
			return true
		}
	}
	return false
}

// match applies one pattern to a path. A subtree is the path itself or one
// beneath it, tested at a separator, so "/private/tmp/**" does not also match
// "/private/tmpfoo".
func (p pattern) match(dir string) bool {
	if p.subtree {
		return dir == p.base || strings.HasPrefix(dir, p.base+"/")
	}
	if ok, err := path.Match(p.base, dir); err == nil && ok {
		return true
	}
	return p.base == dir
}
