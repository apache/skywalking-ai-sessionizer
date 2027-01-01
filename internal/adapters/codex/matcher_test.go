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
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
)

func TestMatcherJudgesAWorkingDirectory(t *testing.T) {
	cases := []struct {
		name             string
		include, exclude []string
		cwd              string
		want             bool
	}{
		{"no pattern", nil, nil, "/w/project", true},
		{"excluded subtree", nil, []string{"/private/tmp/**"}, "/private/tmp/x/y", false},
		{"the subtree's own root", nil, []string{"/private/tmp/**"}, "/private/tmp", false},
		{"a name that only starts the same", nil, []string{"/private/tmp/**"}, "/private/tmpfoo", true},
		{"included", []string{"/w/**"}, nil, "/w/project", true},
		{"not included", []string{"/w/**"}, nil, "/other", false},
		{"excluded wins over included", []string{"/w/**"}, []string{"/w/scratch/**"}, "/w/scratch/a", false},
		{"a glob over the whole path", []string{"/w/*"}, nil, "/w/project", true},
		{"a pattern written with backslashes", nil, []string{`C:\tmp\**`}, `C:\tmp\a`, false},
		{"blank patterns are none", []string{" "}, []string{""}, "/w/project", true},
	}
	for _, c := range cases {
		if got := codex.NewMatcher(c.include, c.exclude).Match(codex.Session{Cwd: c.cwd}); got != c.want {
			t.Errorf("%s: Match(%q) = %v, want %v", c.name, c.cwd, got, c.want)
		}
	}
}

// A session whose header names no working directory has none to judge.
// Nothing excludes it, and an include pattern cannot name it.
func TestMatcherOnASessionWithNoWorkingDirectory(t *testing.T) {
	s := codex.Session{}
	if !codex.NewMatcher(nil, []string{"/private/tmp/**"}).Match(s) {
		t.Fatal("excluded with no working directory to exclude")
	}
	if codex.NewMatcher([]string{"/w/**"}, nil).Match(s) {
		t.Fatal("included with no working directory to include")
	}
	var none *codex.Matcher
	if !none.Match(s) {
		t.Fatal("no matcher leaves a session out")
	}
}
