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

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/config"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/verify"
	"github.com/apache/skywalking-ai-sessionizer/internal/view"
)

// Every record here is made up, in the shape Codex writes.
const (
	codexSession = "01a00000-0000-7000-8000-0000000000c1"
	codexChild   = "01a00000-0000-7000-8000-0000000000c2"
	codexTurn    = "01a00000-0000-7000-8000-0000000000ca"
)

// codexHome writes a Codex home with one session of two threads: the thread
// a person started, with one turn, and a thread it started.
func codexHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	write := func(rel string, lines ...string) {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	line := func(at, typ, payload string) string {
		return `{"timestamp":"2026-12-01T10:00:` + at + `.000Z","type":"` + typ + `","payload":` + payload + `}`
	}
	turn := `"turn_id":"` + codexTurn + `"`
	write("sessions/2026/12/01/rollout-2026-12-01T10-00-00-"+codexSession+".jsonl",
		line("00", "session_meta", `{"id":"`+codexSession+`","session_id":"`+codexSession+`","thread_source":"user","cwd":"/w/project","cli_version":"0.180.0"}`),
		line("01", "event_msg", `{"type":"task_started",`+turn+`}`),
		line("02", "event_msg", `{"type":"item_completed",`+turn+`,"item":{"type":"UserMessage","id":"item-1","content":[{"type":"text","text":"say hello"}]}}`),
		line("03", "response_item", `{"type":"message","id":"msg-1","role":"assistant","content":[{"type":"output_text","text":"hello"}],`+
			`"internal_chat_message_metadata_passthrough":{`+turn+`}}`),
		line("04", "event_msg", `{"type":"task_complete",`+turn+`,"duration_ms":1200}`),
	)
	write("sessions/2026/12/01/rollout-2026-12-01T10-00-30-"+codexChild+".jsonl",
		line("30", "session_meta", `{"id":"`+codexChild+`","session_id":"`+codexSession+`","parent_thread_id":"`+codexSession+`","thread_source":"subagent","agent_path":"/root/helper","cwd":"/w/project","cli_version":"0.180.0"}`),
	)
	return home
}

func codexAdapter(home string) config.Adapter {
	return config.Adapter{Name: config.AdapterCodexLocal, Enabled: true, SourceRoot: home,
		Collector: config.Collector{Mode: config.ModeOnce, MaxDeltaBytes: 2 << 20}}
}

// asz sources lists a Codex session with its threads and its working
// directory, and says what is there and is not read.
func TestSourcesListsCodexSessions(t *testing.T) {
	home := codexHome(t)
	for _, rel := range []string{
		"sessions/2026/11/01/rollout-2026-11-01T10-00-00-01a00000-0000-7000-8000-0000000000c3.jsonl.zst",
		"archived_sessions/rollout-2026-10-01T10-00-00-01a00000-0000-7000-8000-0000000000c4.jsonl",
		"sessions/2026/11/02/rollout-2026-11-02T10-00-00-" + codexSession + "_01a00000-0000-7000-8000-0000000000c5.jsonl",
	} {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Storage.Root = t.TempDir()
	out := stdoutOf(t, func() {
		if err := cmdSources(cfg, codexAdapter(home), false); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{
		"codex root : " + home,
		codexSession + "  2        /w/project",
		"1 session(s), 2 thread(s)",
		"not read   : 1 thread file(s) Codex compressed",
		"not read   : 1 thread file(s) under archived_sessions",
		"not read   : 1 file(s) named as a thread's file is, whose name does not give one thread's id",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sources does not say %q:\n%s", want, out)
		}
	}

	// A filter that leaves the session out says so, and lists nothing.
	ad := codexAdapter(home)
	ad.Exclude = []string{"/w/**"}
	out = stdoutOf(t, func() {
		if err := cmdSources(cfg, ad, false); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "filtered   : 1 session(s) excluded by config") || strings.Contains(out, codexSession) {
		t.Errorf("an excluded session:\n%s", out)
	}
}

// A pass lands a Codex session, both its threads and the name its first
// input gives it, and parses it. The pass after it finds nothing new.
func TestAPassCollectsCodex(t *testing.T) {
	zone := storage.NewZone(t.TempDir())
	ref, err := newRefresher(view.New(zone, nil), zone, []config.Adapter{codexAdapter(codexHome(t))}, noMetrics, 2<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.close)
	out := stdoutOf(t, func() {
		if err := ref.pass(); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "sessions=1 landed=2 records=7 rounds=1") {
		t.Fatalf("the first pass printed %q", out)
	}
	// The report counts the name's file beside the two threads' files.
	rep, err := verify.Session(zone, codexSession)
	if err != nil || rep.Problems != 0 || rep.Records != 7 || len(rep.Streams) != 3 {
		t.Fatalf("verify: %+v %v", rep, err)
	}
	if out := stdoutOf(t, func() { _ = ref.pass() }); strings.Contains(out, "landed=") && !strings.Contains(out, "landed=0") {
		t.Fatalf("the second pass landed again: %q", out)
	}
	// asz server judges a session only when it worked outside the root, and
	// reads that from what landed.
	if o, err := originOf(zone, codexSession); err != nil || o != "outside" {
		t.Fatalf("origin = %q, %v, want outside", o, err)
	}
}

// Codex keeps a thread's file for as long as nobody deletes it, so a
// retirement always warns, as it does for Kiro.
func TestRetentionWarningForCodex(t *testing.T) {
	cfg := warningConfig(t, "7d")
	cfg.Adapters = []config.Adapter{{Name: config.AdapterCodexLocal, Enabled: true}}
	checkWarningText(t, warningText(t, cfg), "Codex keeps a session until it is deleted; storage.retention.retire_after is", "A session resumed after it is retired is not collected.")
}
