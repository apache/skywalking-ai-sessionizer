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

package claudecode_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/claudecode"
)

func TestSlugify(t *testing.T) {
	// '/', '.' and ' ' all collapse to '-', which is why the transform is not
	// reversible and why configuration only ever slugifies forward.
	cases := map[string]string{
		"/Users/w/github/skywalking-horizon-ui":  "-Users-w-github-skywalking-horizon-ui",
		"/private/tmp/agentsessionizer-v04.psix": "-private-tmp-agentsessionizer-v04-psix",
		"/Users/w/Library/Application Support/X": "-Users-w-Library-Application-Support-X",
	}
	for in, want := range cases {
		if got := claudecode.Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionIDCaseSensitive(t *testing.T) {
	// Real corpora contain uppercase session ids, so matching must accept them
	// while comparisons stay byte-exact.
	upper := "41090DAB-113C-432A-8594-520FA2A7DA4A"
	if !claudecode.IsSessionID(upper) {
		t.Errorf("uppercase session id rejected: %s", upper)
	}
	if claudecode.IsSessionID("memory") {
		t.Error("memory must not be treated as a session id")
	}
	if claudecode.IsSessionID("not-a-uuid") {
		t.Error("non-uuid accepted as session id")
	}
}

// buildTree writes a synthetic source tree covering every discovery case.
func buildTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const sess = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const agent1 = "a1111111111111111"
	const agent2 = "a2222222222222222"

	// Main transcript and a direct child, under project A.
	write("-proj-a/"+sess+".jsonl", "{\"type\":\"user\",\"uuid\":\"u1\"}\n")
	write("-proj-a/"+sess+"/subagents/agent-"+agent1+".jsonl", "{\"type\":\"user\"}\n")
	write("-proj-a/"+sess+"/subagents/agent-"+agent1+".meta.json", `{"agentType":"general-purpose","spawnDepth":1}`)
	// A workflow run: child stream, journal and manifest.
	write("-proj-a/"+sess+"/subagents/workflows/wf_r1/agent-"+agent2+".jsonl", "{\"type\":\"user\"}\n")
	write("-proj-a/"+sess+"/subagents/workflows/wf_r1/journal.jsonl", "{\"type\":\"started\",\"agentId\":\""+agent2+"\"}\n")
	write("-proj-a/"+sess+"/workflows/wf_r1.json", `{"runId":"wf_r1","status":"completed"}`)

	// The SAME session also has a directory under project B, which is what
	// happens when a child agent runs in a different working directory.
	write("-proj-b/"+sess+"/subagents/agent-a3333333333333333.jsonl", "{\"type\":\"user\"}\n")

	// Noise that must be ignored.
	write("-proj-a/memory/notes.md", "not a session")
	write("-proj-a/not-a-uuid.jsonl", "{}")
	return root
}

func TestDiscoverIsSessionFirst(t *testing.T) {
	root := buildTree(t)
	sessions, err := claudecode.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("got %d sessions, want 1 (session-first grouping should merge across dirs)", len(sessions))
	}
	s := sessions[0]
	if len(s.Dirs) != 2 {
		t.Errorf("got %d source dirs, want 2: %v", len(s.Dirs), s.Dirs)
	}

	count := map[claudecode.SourceKind]int{}
	for _, src := range s.Sources {
		count[src.Kind]++
	}
	want := map[claudecode.SourceKind]int{
		claudecode.SrcMainTranscript:   1,
		claudecode.SrcAgentTranscript:  3, // direct + workflow + the one under project B
		claudecode.SrcAgentMeta:        1,
		claudecode.SrcJournal:          1,
		claudecode.SrcWorkflowManifest: 1,
	}
	for k, w := range want {
		if count[k] != w {
			t.Errorf("kind %d: got %d, want %d", k, count[k], w)
		}
	}
}

func TestDiscoverExcludesMemoryDir(t *testing.T) {
	root := buildTree(t)
	sessions, err := claudecode.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.ID == "memory" {
			t.Fatal("memory directory was treated as a session")
		}
	}
}
