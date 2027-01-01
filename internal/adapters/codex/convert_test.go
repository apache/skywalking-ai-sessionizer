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
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/pkg/changes"
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// Every record here is made up. Each has the keys and the nesting measured
// in Codex's own files, and none of their content.

const turnID = "01a00000-0000-7000-8000-0000000000aa"

// envelope puts a payload in the line Codex writes around it.
func envelope(typ, payload string) string {
	return `{"timestamp":"2026-12-01T10:00:00.000Z","ordinal":7,"type":"` + typ + `","payload":` + payload + `}`
}

// item is a response item with the turn it belongs to.
func item(fields string) string {
	return envelope("response_item", `{`+fields+`,"internal_chat_message_metadata_passthrough":{"turn_id":"`+turnID+`"}}`)
}

func convert(line string) *sessiondata.Record {
	return codex.Convert(codex.Source{Session: rootID, Thread: rootID, Stream: "main"}, 3, 40, []byte(line))
}

// convertIn converts a line of a thread with the given origin, its header's
// thread_source.
func convertIn(origin, line string) *sessiondata.Record {
	return codex.Convert(codex.Source{Session: rootID, Thread: rootID, Stream: "main", Origin: origin}, 3, 40, []byte(line))
}

// shown is the event for an item the interface showed.
func shown(item string) string {
	return envelope("event_msg", `{"type":"item_completed","thread_id":"`+rootID+`","turn_id":"`+turnID+`","item":`+item+`}`)
}

func kinds(rec *sessiondata.Record) []sessiondata.PartKind {
	out := make([]sessiondata.PartKind, len(rec.Parts))
	for i, p := range rec.Parts {
		out[i] = p.Kind
	}
	return out
}

// wholeLine reports whether a record keeps the line it was read from.
func wholeLine(rec *sessiondata.Record, line string) bool {
	if len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartUnknown {
		return false
	}
	raw, err := rec.Parts[0].Raw()
	return err == nil && string(raw) == line
}

func TestConvertSaysWhereTheLineLay(t *testing.T) {
	line := item(`"type":"message","id":"msg_1","role":"assistant","content":[]`)
	rec := convert(line)
	if rec.Ord != 3 || rec.Off != 40 || rec.Bytes != len(line) || len(rec.Sha) != 12 ||
		rec.Time != "2026-12-01T10:00:00.000Z" {
		t.Fatalf("record = %+v", rec)
	}
}

func TestConvertAModelMessage(t *testing.T) {
	rec := convert(item(`"type":"message","id":"msg_1","role":"assistant","phase":"final_answer",` +
		`"content":[{"type":"output_text","text":"first"},{"type":"output_text","text":"second","annotations":[]}]`))
	if rec.From != sessiondata.FromAgent || rec.ID != "msg_1" || rec.Run != turnID {
		t.Fatalf("record = %+v", rec)
	}
	// No item names the response it came in, so the record names no call.
	if rec.Call != "" || rec.Usage != nil || len(rec.Flags) != 0 {
		t.Fatalf("a message was given a call, a usage or a flag: %+v", rec)
	}
	if len(rec.Parts) != 2 || rec.Parts[0].Kind != sessiondata.PartText || rec.Parts[0].Text != "first" ||
		rec.Parts[1].Text != "second" || rec.Parts[1].Bytes != len("second") {
		t.Fatalf("parts = %+v", rec.Parts)
	}
}

func TestConvertKeepsAPieceThatIsNotText(t *testing.T) {
	piece := `{"type":"refusal","refusal":"no"}`
	rec := convert(item(`"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a"},` + piece + `]`))
	if !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartText, sessiondata.PartUnknown}) {
		t.Fatalf("parts = %+v", rec.Parts)
	}
	if raw, err := rec.Parts[1].Raw(); err != nil || string(raw) != piece {
		t.Fatalf("the piece was not kept: %s %v", raw, err)
	}
}

func TestConvertReasoning(t *testing.T) {
	sealed := strings.Repeat("A", 120)

	rec := convert(item(`"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"a thought"}],` +
		`"content":null,"encrypted_content":"` + sealed + `"`))
	if rec.From != sessiondata.FromAgent || rec.ID != "rs_1" || rec.Run != turnID {
		t.Fatalf("record = %+v", rec)
	}
	if len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartReasoning || rec.Parts[0].Text != "a thought" ||
		rec.Parts[0].State != model.ContentAvailable {
		t.Fatalf("parts = %+v", rec.Parts)
	}
	// The encrypted thought is left out, and the record says how much.
	want := []sessiondata.Drop{{What: "encrypted reasoning", Bytes: 120, Why: sessiondata.WhyProviderEncrypted}}
	if !reflect.DeepEqual(rec.Dropped, want) {
		t.Fatalf("dropped = %+v", rec.Dropped)
	}
	if strings.Contains(string(mustLine(t, rec)), sealed) {
		t.Fatal("the encrypted thought was landed")
	}

	// A thought with no summary is still a step, with nothing to read.
	rec = convert(item(`"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"` + sealed + `"`))
	if len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartReasoning || rec.Parts[0].Text != "" ||
		rec.Parts[0].State != model.ContentUnavailable {
		t.Fatalf("parts = %+v", rec.Parts)
	}
}

// mustLine is the record as it would be landed.
func mustLine(t *testing.T, rec *sessiondata.Record) []byte {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestConvertAFunctionCall(t *testing.T) {
	rec := convert(item(`"type":"function_call","id":"fc_1","name":"js","namespace":"mcp__node_repl",` +
		`"arguments":"{\"code\":\"1 + 1\"}","call_id":"call_1"`))
	if rec.From != sessiondata.FromAgent || rec.ID != "fc_1" || rec.Run != turnID || len(rec.Parts) != 1 {
		t.Fatalf("record = %+v", rec)
	}
	p := rec.Parts[0]
	if p.Kind != sessiondata.PartCall || p.ID != "call_1" || p.Name != "js" || p.Server != "node_repl" || p.ServerTool != "js" {
		t.Fatalf("part = %+v", p)
	}
	// The arguments are JSON inside a string, and the JSON is what is kept.
	if string(p.Data) != `{"code":"1 + 1"}` {
		t.Fatalf("input = %s", p.Data)
	}

	// A namespace that is no MCP server's names no server.
	rec = convert(item(`"type":"function_call","id":"fc_2","name":"sleep","namespace":"clock","arguments":"{}","call_id":"call_2"`))
	if p := rec.Parts[0]; p.Server != "" || p.ServerTool != "" || p.Name != "sleep" {
		t.Fatalf("part = %+v", p)
	}

	// Arguments that are not JSON stay as they came.
	rec = convert(item(`"type":"function_call","id":"fc_3","name":"wait","arguments":"not json","call_id":"call_3"`))
	if string(rec.Parts[0].Data) != `"not json"` {
		t.Fatalf("input = %s", rec.Parts[0].Data)
	}

	// So do arguments that hold a byte that is not valid UTF-8. Read out of
	// their string, the byte became U+FFFD and nothing said so. Left as
	// they came, the writer takes them out and says why.
	bad := "\"{\\\"path\\\":\\\"a\xffb\\\"}\""
	rec = convert(item(`"type":"function_call","id":"fc_4","name":"read","arguments":` + bad + `,"call_id":"call_4"`))
	if string(rec.Parts[0].Data) != bad {
		t.Fatalf("input = %q, want the bytes as they came", rec.Parts[0].Data)
	}
}

func TestConvertACustomToolCall(t *testing.T) {
	rec := convert(item(`"type":"custom_tool_call","id":"ctc_1","status":"completed","call_id":"call_1","name":"exec","input":"const a = 1;\nreturn a;"`))
	p := rec.Parts[0]
	if rec.From != sessiondata.FromAgent || p.Kind != sessiondata.PartCall || p.ID != "call_1" || p.Name != "exec" {
		t.Fatalf("record = %+v", rec)
	}
	// A custom tool takes a script or a patch, never JSON: it stays a string.
	if string(p.Data) != `"const a = 1;\nreturn a;"` {
		t.Fatalf("input = %s", p.Data)
	}
}

func TestConvertAToolResult(t *testing.T) {
	for _, typ := range []string{"function_call_output", "custom_tool_call_output"} {
		// One string.
		rec := convert(item(`"type":"` + typ + `","id":"out_1","call_id":"call_1","output":"done"`))
		p := rec.Parts[0]
		if rec.From != sessiondata.FromExternal || rec.ID != "out_1" || rec.Run != turnID ||
			p.Kind != sessiondata.PartResult || p.Of != "call_1" || p.Text != "done" || len(p.Data) != 0 {
			t.Fatalf("%s as a string: %+v", typ, rec)
		}
		// A result is not what a person typed, and is not injected context.
		if len(rec.Flags) != 0 {
			t.Fatalf("%s was given flags: %v", typ, rec.Flags)
		}

		// A list of text reads as its text.
		rec = convert(item(`"type":"` + typ + `","id":"out_2","call_id":"call_1","output":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]`))
		if p := rec.Parts[0]; p.Text != "a\nb" || len(p.Data) != 0 || p.Bytes != 3 {
			t.Fatalf("%s as a list of text: %+v", typ, p)
		}

		// A list with an image travels whole beside its text.
		list := `[{"type":"input_text","text":"a"},{"type":"input_image","detail":"high","image_url":"data:image/png;base64,AAAA"}]`
		rec = convert(item(`"type":"` + typ + `","id":"out_3","call_id":"call_1","output":` + list))
		if p := rec.Parts[0]; p.Text != "a" || string(p.Data) != list || p.Bytes != len(list) {
			t.Fatalf("%s with an image: %+v", typ, p)
		}

		// An empty result is still the call's result.
		rec = convert(item(`"type":"` + typ + `","id":"out_4","call_id":"call_1","output":""`))
		if p := rec.Parts[0]; p.Kind != sessiondata.PartResult || p.Of != "call_1" || p.Text != "" {
			t.Fatalf("%s with nothing: %+v", typ, p)
		}
	}
}

func TestConvertHowAScriptEnded(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		output string
		failed *bool
	}{
		"threw":                      {`[{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\nOutput:\n"},{"type":"input_text","text":"Script error:\nError: made up"}]`, &yes},
		"completed":                  {`[{"type":"input_text","text":"Script completed\nWall time 0.1 seconds\nOutput:\n"},{"type":"input_text","text":"ok"}]`, &no},
		"completed and said nothing": {`"Script completed\nWall time 0.1 seconds\nOutput:\n"`, &no},
		"still runs":                 {`"Script running with cell ID 1\nWall time 1.1 seconds\nOutput:\n"`, nil},
		"terminated":                 {`"Script terminated\nWall time 1.1 seconds\nOutput:\n"`, nil},
		"printed the words":          {`[{"type":"input_text","text":"Script completed\nWall time 0.1 seconds\nOutput:\n"},{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\n"}]`, &no},
		"another tool's words":       {`"Script failed\nto load"`, nil},
		"another tool's list":        {`[{"type":"input_text","text":"done"},{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\n"}]`, nil},
		"an image first":             {`[{"type":"input_image","image_url":"data:image/png;base64,AAAA"},{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\n"}]`, nil},
		"an image after the head":    {`[{"type":"input_text","text":"Script failed\nWall time 0.0 seconds\nOutput:\n"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]`, &yes},
		"nothing":                    {`""`, nil},
		"no list":                    {`[]`, nil},
	} {
		for _, typ := range []string{"function_call_output", "custom_tool_call_output"} {
			rec := convert(item(`"type":"` + typ + `","id":"out_1","call_id":"call_1","output":` + c.output))
			if got := rec.Parts[0].Failed; !reflect.DeepEqual(got, c.failed) {
				t.Errorf("%s, %s: failed = %v", name, typ, got)
			}
		}
	}
}

func TestConvertUsage(t *testing.T) {
	rec := convert(envelope("token_usage_record", `{"thread_id":"`+rootID+`","turn_id":"`+turnID+`","response_id":"resp_1",`+
		`"usage":{"input_tokens":1000,"cached_input_tokens":800,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":20,"total_tokens":1050}}`))
	// Codex counts the cached tokens inside the input. The format counts
	// them apart.
	want := &sessiondata.Usage{Input: 200, Output: 50, CacheRead: 800}
	if !reflect.DeepEqual(rec.Usage, want) {
		t.Fatalf("usage = %+v", rec.Usage)
	}
	if rec.From != sessiondata.FromRuntime || rec.Run != turnID || rec.Call != "" || rec.ID != "" || rec.Model != "" {
		t.Fatalf("record = %+v", rec)
	}
	if !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartData}) || !strings.Contains(string(rec.Parts[0].Data), `"resp_1"`) {
		t.Fatalf("the usage record was not kept: %+v", rec.Parts)
	}

	rec = convert(envelope("token_usage_record", `{"turn_id":"`+turnID+`","model":"a-model","usage":{"input_tokens":5,"cached_input_tokens":0,"output_tokens":1}}`))
	if rec.Model != "a-model" || rec.Usage.Input != 5 {
		t.Fatalf("record = %+v", rec)
	}

	// Codex counts the tokens written to the cache inside the input too.
	// Each token of the input is counted once: the three counts add up to
	// what Codex calls the input.
	for name, tc := range map[string]struct {
		counts string
		want   sessiondata.Usage
	}{
		"read and written": {`"input_tokens":1000,"cached_input_tokens":400,"cache_write_input_tokens":500,"output_tokens":10`,
			sessiondata.Usage{Input: 100, Output: 10, CacheRead: 400, CacheWrite: 500}},
		"all of it written": {`"input_tokens":60,"cached_input_tokens":0,"cache_write_input_tokens":60,"output_tokens":1`,
			sessiondata.Usage{Output: 1, CacheWrite: 60}},
		// Counts that say more than the input holds leave no input, and
		// none below 0.
		"more than the input": {`"input_tokens":100,"cached_input_tokens":80,"cache_write_input_tokens":60,"output_tokens":1`,
			sessiondata.Usage{Output: 1, CacheRead: 80, CacheWrite: 60}},
		"a count below 0": {`"input_tokens":100,"cached_input_tokens":-5,"cache_write_input_tokens":-7,"output_tokens":1`,
			sessiondata.Usage{Input: 100, Output: 1}},
	} {
		rec := convert(envelope("token_usage_record", `{"turn_id":"`+turnID+`","usage":{`+tc.counts+`}}`))
		if rec.Usage == nil || *rec.Usage != tc.want {
			t.Errorf("%s: usage = %+v, want %+v", name, rec.Usage, tc.want)
		}
	}
}

func TestConvertTheEndOfATurn(t *testing.T) {
	rec := convert(envelope("event_msg", `{"type":"task_complete","turn_id":"`+turnID+`","completed_at":1796119200,"duration_ms":4200}`))
	if rec.Run != turnID || !reflect.DeepEqual(rec.Flags, []string{"turn_duration"}) {
		t.Fatalf("record = %+v", rec)
	}
	// The measurement comes first, under the name a turn's length is read by.
	if len(rec.Parts) != 2 || string(rec.Parts[0].Data) != `{"durationMs":4200}` ||
		!strings.Contains(string(rec.Parts[1].Data), `"completed_at"`) {
		t.Fatalf("parts = %+v", rec.Parts)
	}

	// A turn with no measurement is not given one.
	rec = convert(envelope("event_msg", `{"type":"task_complete","turn_id":"`+turnID+`","completed_at":1796119200}`))
	if len(rec.Flags) != 0 || len(rec.Parts) != 1 {
		t.Fatalf("record = %+v", rec)
	}

	rec = convert(envelope("event_msg", `{"type":"turn_aborted","turn_id":"`+turnID+`","reason":"interrupted","duration_ms":10}`))
	if rec.Run != turnID || !reflect.DeepEqual(rec.Flags, []string{"notice"}) {
		t.Fatalf("an aborted turn: %+v", rec)
	}

	rec = convert(envelope("event_msg", `{"type":"task_started","turn_id":"`+turnID+`","started_at":1796119100}`))
	if rec.Run != turnID || len(rec.Flags) != 0 || !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartData}) {
		t.Fatalf("a started turn: %+v", rec)
	}
}

func TestConvertAHeader(t *testing.T) {
	header := func(id, parent, more string) string {
		p := `{"session_id":"` + rootID + `","id":"` + id + `","base_instructions":{"text":"be useful"}`
		if parent != "" {
			p += `,"parent_thread_id":"` + parent + `"`
		}
		return envelope("session_meta", p+more+`}`)
	}
	child := codex.Source{Session: rootID, Thread: nestedID, Stream: nestedID}

	// The header holds the system prompt, so a reader can withhold it.
	rec := convert(header(rootID, "", ""))
	if !reflect.DeepEqual(rec.Flags, []string{"injected", sessiondata.FlagSystemPrompt}) || rec.StartedBy != "" || rec.From != sessiondata.FromRuntime {
		t.Fatalf("a root header: %+v", rec)
	}
	if !strings.Contains(string(rec.Parts[0].Data), `"be useful"`) {
		t.Fatalf("the header was not kept: %+v", rec.Parts)
	}

	// Tools a client added come with their schemas.
	rec = convert(header(rootID, "", `,"dynamic_tools":[{"name":"t"}]`))
	if !reflect.DeepEqual(rec.Flags, []string{"injected", sessiondata.FlagSystemPrompt, sessiondata.FlagToolSchemas}) {
		t.Fatalf("flags = %v", rec.Flags)
	}

	// A thread the main thread started, and one a child started.
	rec = codex.Convert(child, 1, 0, []byte(header(nestedID, rootID, "")))
	if rec.StartedBy != "main" {
		t.Fatalf("started by %q", rec.StartedBy)
	}
	rec = codex.Convert(child, 1, 0, []byte(header(nestedID, childID, "")))
	if rec.StartedBy != childID {
		t.Fatalf("started by %q", rec.StartedBy)
	}

	// A copy of another thread's header says nothing about this thread.
	rec = codex.Convert(child, 2, 90, []byte(header(childID, rootID, "")))
	if rec.StartedBy != "" {
		t.Fatalf("a copied header named who started the thread: %q", rec.StartedBy)
	}
}

func TestConvertTheSettingsOfATurn(t *testing.T) {
	settings := func(instructions string) string {
		return envelope("turn_context", `{"turn_id":"`+turnID+`","model":"a-model","summary":"auto",`+
			`"collaboration_mode":{"mode":"default","settings":{"model":"a-model","developer_instructions":`+instructions+`}}}`)
	}
	rec := convert(settings(`null`))
	if rec.Run != turnID || len(rec.Flags) != 0 || !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartData}) {
		t.Fatalf("settings with no instructions: %+v", rec)
	}
	rec = convert(settings(`"plan first"`))
	if !reflect.DeepEqual(rec.Flags, []string{sessiondata.FlagSystemPrompt}) {
		t.Fatalf("settings with instructions: %v", rec.Flags)
	}
}

// What a person typed is the item the interface showed, in a thread a person
// started. It is input from outside the agent, under the item's own id.
func TestConvertWhatAPersonTyped(t *testing.T) {
	rec := convertIn("user", shown(`{"type":"UserMessage","id":"item-7","client_id":"c-1",`+
		`"content":[{"type":"text","text":"fix the login","text_elements":[]}]}`))
	if rec.From != sessiondata.FromExternal || rec.Trigger != model.TriggerExternal ||
		!reflect.DeepEqual(rec.Flags, []string{"external_input"}) {
		t.Fatalf("not read as input from a person: from=%q trigger=%q flags=%v", rec.From, rec.Trigger, rec.Flags)
	}
	if rec.ID != "item-7" || rec.Run != turnID {
		t.Fatalf("id=%q run=%q, want the item's id and the event's turn", rec.ID, rec.Run)
	}
	if len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartText || rec.Parts[0].Text != "fix the login" {
		t.Fatalf("parts: %+v", rec.Parts)
	}
}

// An image a person pasted is media, its type and its base64 taken from the
// data URL. An image named by a path on the person's disk is kept as it came:
// the file is not read.
func TestConvertAnImageAPersonSent(t *testing.T) {
	const local = `{"type":"local_image","path":"/made/up/shot.png"}`
	rec := convertIn("user", shown(`{"type":"UserMessage","id":"item-8","content":[`+
		`{"type":"text","text":"what is this","text_elements":[]},`+
		`{"type":"image","image_url":"data:image/png;base64,QUJD"},`+local+`]}`))
	want := []sessiondata.PartKind{sessiondata.PartText, sessiondata.PartMedia, sessiondata.PartUnknown}
	if !reflect.DeepEqual(kinds(rec), want) {
		t.Fatalf("kinds=%v, want %v", kinds(rec), want)
	}
	img := rec.Parts[1]
	if img.Media != "image/png" || string(img.Data) != `"QUJD"` || img.Bytes != 4 {
		t.Fatalf("the image: media=%q data=%s bytes=%d", img.Media, img.Data, img.Bytes)
	}
	if raw, err := rec.Parts[2].Raw(); err != nil || string(raw) != local {
		t.Fatalf("the image on disk is not kept as it came: %s %v", raw, err)
	}
}

// Only a thread a person started is read so. A thread Codex started holds
// the same item for what its parent or the runtime sent it. A header that
// says nothing of what started the thread is a person's when it names no
// thread it came from, and not when it names one. Any other item the
// interface showed is kept whole too: the exchange already says it.
func TestConvertAShownItemNoPersonTyped(t *testing.T) {
	typed := shown(`{"type":"UserMessage","id":"item-9","content":[{"type":"text","text":"review this","text_elements":[]}]}`)
	for _, src := range []codex.Source{
		{Origin: "subagent", Parent: childID},
		{Origin: "guardian_review", Parent: childID},
		{Origin: "", Parent: childID},
		{Origin: "something_new"},
	} {
		src.Session, src.Thread, src.Stream = rootID, rootID, "main"
		if rec := codex.Convert(src, 3, 40, []byte(typed)); !wholeLine(rec, typed) || rec.From != sessiondata.FromRuntime || rec.Trigger != "" {
			t.Fatalf("origin %q, parent %q: %+v", src.Origin, src.Parent, rec)
		}
	}
	// No thread_source and no thread it came from: a person's.
	if rec := convertIn("", typed); rec.From != sessiondata.FromExternal || rec.ID != "item-9" || rec.Trigger != model.TriggerExternal {
		t.Fatalf("a header that says nothing of what started the thread: %+v", rec)
	}
	said := shown(`{"type":"AgentMessage","id":"item-10","text":"done"}`)
	if rec := convertIn("user", said); !wholeLine(rec, said) {
		t.Fatalf("an item the agent produced: %+v", rec)
	}
}

// Two tools speak to the person while the agent works. What they were given
// is in the item the interface showed and in no message of the exchange, so
// it is something the agent said. Codex marks such an item. Any other of its
// type is a second copy of a message.
func TestConvertWhatAToolSaidToThePerson(t *testing.T) {
	for name, more := range map[string]string{
		"a message":  `"content":[{"type":"Text","text":"which one?"}],"phase":"final_answer","delivery":"async"`,
		"a question": `"content":[{"type":"Text","text":"which one?"}],"phase":"final_answer","delivery":"async","questions":[{"title":"which one?","options":null}]`,
	} {
		rec := convertIn("user", shown(`{"type":"AgentMessage","id":"call_1",`+more+`}`))
		if rec.From != sessiondata.FromAgent || rec.ID != "call_1" || rec.Run != turnID || rec.Trigger != "" || len(rec.Flags) != 0 ||
			!reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartText}) || rec.Parts[0].Text != "which one?" {
			t.Fatalf("%s: %+v", name, rec)
		}
	}
	for name, it := range map[string]string{
		"a copy of a message":       `{"type":"AgentMessage","id":"msg_1","content":[{"type":"Text","text":"done"}],"phase":"final_answer"}`,
		"a delivery never measured": `{"type":"AgentMessage","id":"call_1","content":[{"type":"Text","text":"done"}],"delivery":"other"}`,
		"no id":                     `{"type":"AgentMessage","content":[{"type":"Text","text":"done"}],"delivery":"async"}`,
	} {
		line := shown(it)
		if rec := convertIn("user", line); !wholeLine(rec, line) || rec.ID != "" {
			t.Fatalf("%s: %+v", name, rec)
		}
	}
	// One with nothing in it keeps the item.
	if rec := convertIn("user", shown(`{"type":"AgentMessage","id":"call_1","content":[],"delivery":"async"}`)); len(rec.Parts) != 1 || rec.Parts[0].Kind != sessiondata.PartUnknown {
		t.Fatalf("an empty one: %+v", rec)
	}
}

// A person can ask Codex for a review, and Codex writes what the review's
// thread shows into the file of the thread that asked too: the same item
// under the same id, naming the review's thread, and the start of the
// review's turn, naming the asking thread's turn as the one it runs under.
// Each is kept whole and is nothing of the asking thread: no step, no id
// that would take the place of the review thread's own record, no turn.
func TestConvertKeepsARecordOfAnotherThreadWhole(t *testing.T) {
	asking := codex.Source{Session: rootID, Thread: rootID, Stream: "main", Origin: "user"}
	const reviewTurn = "01a00000-0000-7000-8000-0000000000bb"
	of := func(thread, item string) string {
		return envelope("event_msg", `{"type":"item_completed","thread_id":"`+thread+`","turn_id":"`+reviewTurn+`","item":`+item+`}`)
	}
	started := func(root string) string {
		return envelope("event_msg", `{"type":"task_started","turn_id":"`+reviewTurn+`","root_turn_id":"`+root+`"}`)
	}
	lines := map[string]string{
		"what the review was sent": of(childID, `{"type":"UserMessage","id":"item-1","content":[{"type":"text","text":"review the change"}]}`),
		"a command of the review":  of(childID, `{"type":"CommandExecution","id":"exec-1","source":"unified_exec_startup","status":"completed","command":["git","diff"],"aggregated_output":"x"}`),
		"the review's turn":        started(turnID),
	}
	for name, line := range lines {
		rec := codex.Convert(asking, 3, 40, []byte(line))
		if !wholeLine(rec, line) {
			t.Fatalf("%s: not kept whole: %+v", name, rec.Parts)
		}
		if rec.ID != "" || rec.Run != "" || rec.Tool != "" || rec.Child != "" || rec.Trigger != "" || rec.From != sessiondata.FromRuntime {
			t.Fatalf("%s: read as something: %+v", name, rec)
		}
		if !reflect.DeepEqual(rec.Flags, []string{sessiondata.FlagSystemPrompt, sessiondata.FlagToolSchemas}) {
			t.Fatalf("%s: flags = %v", name, rec.Flags)
		}
	}

	// The review's own file holds the same lines, and there they are read.
	review := codex.Source{Session: rootID, Thread: childID, Stream: childID, Origin: "subagent", Parent: rootID}
	if rec := codex.Convert(review, 3, 40, []byte(lines["a command of the review"])); rec.ID != "exec-1" || rec.Run != reviewTurn {
		t.Fatalf("the command in the review's own file: %+v", rec)
	}
	if rec := codex.Convert(review, 2, 40, []byte(lines["the review's turn"])); wholeLine(rec, lines["the review's turn"]) || rec.Run != reviewTurn {
		t.Fatalf("the turn in the review's own file: %+v", rec)
	}
	// A turn of the asking thread runs under itself, and an event that
	// names no thread is the file's own.
	if rec := codex.Convert(asking, 3, 40, []byte(started(reviewTurn))); rec.Run != reviewTurn {
		t.Fatalf("the asking thread's own turn: %+v", rec)
	}
	own := envelope("event_msg", `{"type":"item_completed","turn_id":"`+turnID+`","item":{"type":"UserMessage","id":"item-2","content":[{"type":"text","text":"hello"}]}}`)
	if rec := codex.Convert(asking, 3, 40, []byte(own)); rec.ID != "item-2" || rec.From != sessiondata.FromExternal {
		t.Fatalf("an event that names no thread: %+v", rec)
	}
}

// Codex starts a thread by itself to review a step, and the model there
// answers with an object that says whether the step may run. That message
// is the decision. It stays what the reviewer returned too, a record from
// the agent, so the review thread ends in a response as any thread does.
func TestConvertWhatAReviewDecided(t *testing.T) {
	message := func(text string) string {
		quoted, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		return item(`"type":"message","role":"assistant","id":"msg_9","phase":"final_answer","content":[{"type":"output_text","text":` + string(quoted) + `}]`)
	}
	said := func(rec *sessiondata.Record, text string) bool {
		return rec.From == sessiondata.FromAgent && rec.ID == "msg_9" && rec.Run == turnID &&
			len(rec.Parts) == 1 && rec.Parts[0].Kind == sessiondata.PartText && rec.Parts[0].Text == text
	}
	decided := func(rec *sessiondata.Record) bool {
		for _, f := range rec.Flags {
			if f == "permission" {
				return true
			}
		}
		return false
	}
	for _, text := range []string{
		`{"risk_level":"low","user_authorization":"high","outcome":"allow","rationale":"reads only"}`,
		`{"outcome":"deny"}`,
	} {
		line := message(text)
		if rec := convertIn("guardian_review", line); !said(rec, text) || !reflect.DeepEqual(rec.Flags, []string{"permission"}) {
			t.Errorf("in a review, %s: %+v", text, rec)
		}
		// The same words in a thread that reviews nothing are what an agent
		// said, and decide nothing.
		for _, origin := range []string{"user", "subagent", ""} {
			if rec := convertIn(origin, line); !said(rec, text) || decided(rec) {
				t.Errorf("origin %q, %s: %+v", origin, text, rec)
			}
		}
	}
	// An answer that is no decision this dialect has measured is what the
	// reviewer said, and nothing more.
	for name, text := range map[string]string{
		"an outcome not measured": `{"outcome":"escalate"}`,
		"no outcome":              `{"rationale":"unsure"}`,
		"not an object":           `allow`,
	} {
		if rec := convertIn("guardian_review", message(text)); !said(rec, text) || decided(rec) {
			t.Errorf("%s: %+v", name, rec)
		}
	}
	two := item(`"type":"message","role":"assistant","id":"msg_9","content":[{"type":"output_text","text":"{\"outcome\":\"allow\"}"},{"type":"output_text","text":"more"}]`)
	if rec := convertIn("guardian_review", two); decided(rec) || len(rec.Parts) != 2 {
		t.Errorf("two pieces: %+v", rec)
	}
	// The interface shows the same answer in an item of its own. It is a
	// second copy, in a review thread as in any other, and stays whole:
	// read as a step too, every review showed its answer twice.
	copied := shown(`{"type":"AgentMessage","id":"msg_9","content":[{"type":"Text","text":"{\"outcome\":\"allow\"}"}],"phase":"final_answer"}`)
	for _, origin := range []string{"guardian_review", "user", "subagent", ""} {
		if rec := convertIn(origin, copied); !wholeLine(rec, copied) || decided(rec) {
			t.Errorf("the item, origin %q: %+v", origin, rec)
		}
	}
}

// A model that works through the exec tool writes a script, and only the item
// the interface showed holds each call the script made. The item is the call
// and its result at once: one record, joined by the item's own id.
func TestConvertACallAScriptMade(t *testing.T) {
	no, yes := false, true
	for name, c := range map[string]struct {
		item                string
		tool, server, input string
		output              string
		failed              *bool
	}{
		"a command": {`{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","make test"],"cwd":"/w",` +
			`"source":"unified_exec_startup","status":"completed","aggregated_output":"ok\n","exit_code":0}`,
			"CommandExecution", "", `["/bin/zsh","-lc","make test"]`, "ok\n", &no},
		"a command that failed": {`{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","false"],` +
			`"status":"failed","aggregated_output":"","exit_code":1}`,
			"CommandExecution", "", `["/bin/zsh","-lc","false"]`, "", &yes},
		"a call to an MCP server": {`{"type":"McpToolCall","id":"exec-1","server":"docs","tool":"search","status":"failed",` +
			`"arguments":{},"result":{"content":[{"type":"text","text":"no such page"},{"type":"image","data":"aGk=","mimeType":"image/png"},` +
			`{"type":"text","text":"try again"}],"isError":true}}`,
			"search", "docs", `{}`, "no such page\ntry again", &yes},
		"a file changed": {`{"type":"FileChange","id":"exec-1","status":"completed","stdout":"Success.\n","stderr":"",` +
			`"changes":{"/w/a.go":{"type":"add","content":"package a\n"}}}`,
			"FileChange", "", `{"/w/a.go":{"type":"add","content":"package a\n"}}`, "Success.\n", &no},
		"a search": {`{"type":"WebSearch","id":"exec-1","query":"go 1.27","action":{"type":"search","queries":["go 1.27"]},"results":[]}`,
			"WebSearch", "", `{"type":"search","queries":["go 1.27"]}`, "", nil},
		"a search of a later Codex": {`{"type":"Extension","kind":"web.search","id":"exec-1","query":"go 1.27",` +
			`"action":{"type":"openPage","url":"https://go.dev"},"results":[]}`,
			"web.search", "", `{"type":"openPage","url":"https://go.dev"}`, "", nil},
		"an image looked at": {`{"type":"ImageView","id":"exec-1","path":"/w/shot.png"}`,
			"ImageView", "", `"/w/shot.png"`, "", nil},
	} {
		line := shown(c.item)
		// A thread Codex started holds them as a thread a person started does.
		for _, origin := range []string{"user", "subagent"} {
			rec := convertIn(origin, line)
			want := []sessiondata.PartKind{sessiondata.PartCall, sessiondata.PartResult}
			if c.tool == "FileChange" {
				// Beside the result, the files it changed.
				want = append(want, sessiondata.PartData)
			}
			if rec.ID != "exec-1" || rec.Run != turnID || rec.From != sessiondata.FromRuntime || len(rec.Flags) != 0 ||
				!reflect.DeepEqual(kinds(rec), want) {
				t.Fatalf("%s: id=%q run=%q from=%q flags=%v kinds=%v", name, rec.ID, rec.Run, rec.From, rec.Flags, kinds(rec))
			}
			call, result := rec.Parts[0], rec.Parts[1]
			if call.ID != "exec-1" || call.Name != c.tool || call.Server != c.server || string(call.Data) != c.input ||
				call.Bytes != len(c.input) {
				t.Fatalf("%s: the call: %+v", name, call)
			}
			if (call.ServerTool != "") != (c.server != "") {
				t.Fatalf("%s: the server's tool: %q", name, call.ServerTool)
			}
			// The result keeps the event whole, so nothing the item says
			// is lost: the exit code, the image, the pages found.
			var event struct {
				Item json.RawMessage `json:"item"`
			}
			if result.Of != "exec-1" || result.Text != c.output || json.Unmarshal(result.Data, &event) != nil ||
				string(event.Item) != c.item {
				t.Fatalf("%s: the result: %+v", name, result)
			}
			if !reflect.DeepEqual(result.Failed, c.failed) {
				t.Fatalf("%s: failed=%v, want %v", name, result.Failed, c.failed)
			}
			if want := len(c.output); want > 0 && result.Bytes != want {
				t.Fatalf("%s: the result's size %d, want %d", name, result.Bytes, want)
			}
		}
	}
}

// A person runs a command of their own by starting a line with an exclamation
// mark. Codex gives its item an id with no prefix and a source that says who
// asked. It is a command and no tool step: a count of what the agent called
// must not hold what a person did by hand.
func TestConvertACommandAPersonRan(t *testing.T) {
	const id = "0b9c1e52-7d43-4a8e-9f10-2c6d5e7a8b90"
	for name, c := range map[string]struct {
		item  string
		texts []string
	}{
		"a command": {`{"type":"CommandExecution","id":"` + id + `","command":["/bin/zsh","-lc","ls"],` +
			`"cwd":"file:///w","source":"user_shell","status":"completed","aggregated_output":"go.mod\n","exit_code":0}`,
			[]string{"/bin/zsh -lc ls", "go.mod\n"}},
		"a command that printed nothing and failed": {`{"type":"CommandExecution","id":"` + id + `","command":["/bin/zsh","-lc","false"],` +
			`"cwd":"file:///w","source":"user_shell","status":"failed","aggregated_output":"","exit_code":1}`,
			[]string{"/bin/zsh -lc false"}},
	} {
		line := shown(c.item)
		rec := convertIn("user", line)
		if rec.ID != id || rec.Run != turnID || rec.From != sessiondata.FromRuntime || !reflect.DeepEqual(rec.Flags, []string{"command"}) {
			t.Fatalf("%s: id=%q run=%q from=%q flags=%v", name, rec.ID, rec.Run, rec.From, rec.Flags)
		}
		var texts []string
		for _, p := range rec.Parts {
			switch p.Kind {
			case sessiondata.PartText:
				texts = append(texts, p.Text)
			case sessiondata.PartCall, sessiondata.PartResult:
				t.Fatalf("%s: a tool's part: %v", name, kinds(rec))
			}
		}
		if !reflect.DeepEqual(texts, c.texts) {
			t.Fatalf("%s: texts %q, want %q", name, texts, c.texts)
		}
		// The event is kept whole after the words, so the exit code is not lost.
		var event struct {
			Item json.RawMessage `json:"item"`
		}
		last := rec.Parts[len(rec.Parts)-1]
		if last.Kind != sessiondata.PartData || json.Unmarshal(last.Data, &event) != nil || string(event.Item) != c.item {
			t.Fatalf("%s: the event: %+v", name, last)
		}
	}
}

// A person who is asked whether a command may run, and says no, leaves the
// command's item with a word for that and nothing the command printed: it
// did not run. The item is the call and the decision on it at once. So the
// record is a step that failed, and a decision whose text is that word.
func TestConvertACommandAPersonDeclined(t *testing.T) {
	item := `{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","curl -sI https://example.org"],` +
		`"cwd":"file:///w","source":"agent","status":"declined"}`
	rec := convertIn("user", shown(item))
	want := []sessiondata.PartKind{sessiondata.PartCall, sessiondata.PartResult, sessiondata.PartText}
	if rec.ID != "exec-1" || rec.Run != turnID || rec.From != sessiondata.FromRuntime ||
		!reflect.DeepEqual(rec.Flags, []string{"permission"}) || !reflect.DeepEqual(kinds(rec), want) {
		t.Fatalf("id=%q run=%q from=%q flags=%v kinds=%v", rec.ID, rec.Run, rec.From, rec.Flags, kinds(rec))
	}
	call, result, word := rec.Parts[0], rec.Parts[1], rec.Parts[2]
	if call.ID != "exec-1" || call.Name != "CommandExecution" || string(call.Data) != `["/bin/zsh","-lc","curl -sI https://example.org"]` {
		t.Fatalf("the call: %+v", call)
	}
	// It did not run. With no word on how it ended it would read as a
	// command that printed nothing.
	if result.Of != "exec-1" || result.Text != "" || result.Failed == nil || !*result.Failed {
		t.Fatalf("the result: %+v", result)
	}
	if word.Text != "declined" {
		t.Fatalf("what was decided: %+v", word)
	}
}

// fileChange is the item for a patch that changed the given files.
func fileChange(status, files string) string {
	return shown(`{"type":"FileChange","id":"exec-1","status":"` + status + `","stdout":"Success.\n","stderr":"","changes":{` + files + `}}`)
}

// A patch Codex applied names each file and what happened to it. The record
// derived beside the result says so in the model's shape, as the patch a
// Claude Code edit records does, so a view shows either the same way.
func TestConvertTheFilesAPatchChanged(t *testing.T) {
	rec := convertIn("user", fileChange("completed",
		`"/w/new.go":{"type":"add","content":"package w\n\nvar A = 1\n"},`+
			`"/w/gone.sql":{"type":"delete","content":"-- old\nselect 1;\n"},`+
			`"/w/edit.go":{"type":"update","move_path":null,"unified_diff":"@@ -1,3 +1,3 @@\n package w\n-var A = 1\n+var A = 2\n \n@@ -9 +9,2 @@\n-// end\n+// end\n+// more\n"}`))
	if len(rec.Parts) != 3 {
		t.Fatalf("parts: %v", kinds(rec))
	}
	r, ok := changes.Decode(rec.Parts[2].Data)
	if !ok || r.Validate() != nil {
		t.Fatalf("the record does not read: %s", rec.Parts[2].Data)
	}
	if r.ID != "exec-1" || r.Tool != "exec-1" || r.ToolName != "FileChange" || r.CapturedBy != changes.CapturedByCodex ||
		r.Basis != changes.BasisRuntimeReported || r.Session != rootID || r.Stream != "main" || r.Time != rec.Time ||
		r.ChangedFiles == nil || *r.ChangedFiles != 3 {
		t.Fatalf("the record's identity: %+v", r)
	}
	// In the order of their paths, whatever order the item names them in.
	type file struct {
		path, op        string
		before, after   bool
		add, del, hunks int
		sized           bool
	}
	want := []file{
		{"/w/edit.go", changes.OpModify, true, true, 3, 2, 2, false},
		{"/w/gone.sql", changes.OpDelete, true, false, 0, 2, 1, true},
		{"/w/new.go", changes.OpCreate, false, true, 3, 0, 1, true},
	}
	for i, w := range want {
		c := r.Changes[i]
		if c.Path != w.path || c.Operation != w.op || c.Before.Present != w.before || c.After.Present != w.after ||
			c.Diff != changes.DiffAvailable || c.Additions == nil || *c.Additions != w.add || *c.Deletions != w.del ||
			len(c.Hunks) != w.hunks {
			t.Fatalf("%s: %+v", w.path, c)
		}
		// A file written or removed whole has its size and its digest. A file
		// updated has neither: Codex records the diff and not the file.
		whole := c.Before
		if w.after && !w.before {
			whole = c.After
		}
		if sized := whole.Bytes != nil && whole.SHA256 != ""; sized != w.sized {
			t.Fatalf("%s: size and digest known=%v, want %v", w.path, sized, w.sized)
		}
	}
	// The header that leaves out a count means one line, and a removed line
	// that starts with two hyphens is a line and no header.
	if h := r.Changes[0].Hunks[1]; h.OldStart != 9 || h.OldLines != 1 || h.NewStart != 9 || h.NewLines != 2 ||
		!reflect.DeepEqual(h.Lines, []string{"-// end", "+// end", "+// more"}) {
		t.Fatalf("the second hunk: %+v", h)
	}
	if h := r.Changes[1].Hunks[0]; !reflect.DeepEqual(h.Lines, []string{"--- old", "-select 1;"}) {
		t.Fatalf("the deleted file's hunk: %+v", h)
	}
}

// The record is all of a patch's files or none. A file whose shape was not
// measured, a diff that does not hold what its header counts, and a patch
// that did not run leave the step with its call and its result alone.
func TestConvertAPatchWithNoChangeRecord(t *testing.T) {
	good := `"/w/a.go":{"type":"add","content":"package a\n"}`
	for name, line := range map[string]string{
		"a file moved":              fileChange("completed", good+`,"/w/b.go":{"type":"update","move_path":"/w/c.go","unified_diff":"@@ -1 +1 @@\n-a\n+b\n"}`),
		"a type never measured":     fileChange("completed", good+`,"/w/b.go":{"type":"chmod"}`),
		"an add with no content":    fileChange("completed", `"/w/a.go":{"type":"add"}`),
		"a diff with a file header": fileChange("completed", `"/w/b.go":{"type":"update","move_path":null,"unified_diff":"--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-a\n+b\n"}`),
		"a hunk short of its count": fileChange("completed", `"/w/b.go":{"type":"update","move_path":null,"unified_diff":"@@ -1,2 +1,2 @@\n-a\n+b\n"}`),
		"a missing last newline":    fileChange("completed", `"/w/b.go":{"type":"update","move_path":null,"unified_diff":"@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n"}`),
		"a diff cut short":          fileChange("completed", `"/w/b.go":{"type":"update","move_path":null,"unified_diff":"@@ -1 +1 @@\n-a\n+b"}`),
		"a patch that failed":       fileChange("failed", good),
	} {
		rec := convertIn("user", line)
		if !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartCall, sessiondata.PartResult}) {
			t.Fatalf("%s: %v", name, kinds(rec))
		}
	}
}

// An item that repeats a call of the exchange carries that call's id, and
// the exchange is its step. An item whose shape this dialect has not
// measured is no step either. Each is kept whole.
func TestConvertAShownCallThatIsNoStep(t *testing.T) {
	for name, item := range map[string]string{
		"a call of the exchange":             `{"type":"McpToolCall","id":"call_7","server":"docs","tool":"search","status":"completed","arguments":{},"result":{"content":[],"isError":false}}`,
		"a wait of the exchange":             `{"type":"Extension","kind":"clock.sleep","id":"call_8","durationMs":500}`,
		"no id":                              `{"type":"CommandExecution","command":["ls"],"status":"completed","aggregated_output":""}`,
		"a person's with no id":              `{"type":"CommandExecution","command":["ls"],"source":"user_shell","status":"completed","aggregated_output":""}`,
		"a person's with no input":           `{"type":"CommandExecution","id":"0b9c1e52-7d43-4a8e-9f10-2c6d5e7a8b90","source":"user_shell","status":"completed","aggregated_output":""}`,
		"a person's never measured":          `{"type":"CommandExecution","id":"0b9c1e52-7d43-4a8e-9f10-2c6d5e7a8b90","command":["ls"],"source":"user_shell","status":"declined"}`,
		"a source never measured":            `{"type":"CommandExecution","id":"0b9c1e52-7d43-4a8e-9f10-2c6d5e7a8b90","command":["ls"],"source":"other","status":"completed","aggregated_output":""}`,
		"a type never measured":              `{"type":"DynamicToolCall","id":"exec-1","namespace":"n","tool":"t","arguments":{},"status":"failed","success":false}`,
		"an ending never measured":           `{"type":"CommandExecution","id":"exec-1","command":["ls"],"status":"other","aggregated_output":""}`,
		"a declined call that is no command": `{"type":"McpToolCall","id":"exec-1","server":"docs","tool":"search","status":"declined","arguments":{}}`,
		"no input":                           `{"type":"CommandExecution","id":"exec-1","status":"completed","aggregated_output":""}`,
		"an MCP call with no tool":           `{"type":"McpToolCall","id":"exec-1","server":"docs","status":"completed","arguments":{}}`,
		"another kind":                       `{"type":"Extension","kind":"clock.sleep","id":"exec-1","action":{"type":"sleep"}}`,
	} {
		line := shown(item)
		if rec := convertIn("user", line); !wholeLine(rec, line) || rec.ID != "" {
			t.Fatalf("%s: %+v", name, rec)
		}
	}
}

// The notice that a thread was started names the call that asked for it and
// the thread it started. It is read in any thread: a thread a call started
// can start one of its own.
func TestConvertTheCallThatStartedAThread(t *testing.T) {
	started := shown(`{"type":"SubAgentActivity","id":"call_9","kind":"started",` +
		`"agent_thread_id":"` + childID + `","agent_path":"/root/helper"}`)
	for _, origin := range []string{"user", "subagent"} {
		rec := convertIn(origin, started)
		if rec.Tool != "call_9" || rec.Child != childID || rec.Run != turnID {
			t.Fatalf("origin %q: tool=%q child=%q run=%q", origin, rec.Tool, rec.Child, rec.Run)
		}
		if rec.From != sessiondata.FromRuntime || len(rec.Flags) != 0 ||
			!reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartData}) {
			t.Fatalf("origin %q: from=%q flags=%v kinds=%v", origin, rec.From, rec.Flags, kinds(rec))
		}
	}
	// What happened to the thread afterwards starts nothing, and a notice
	// that names no call or no thread joins nothing. Each is kept whole.
	for _, item := range []string{
		`{"type":"SubAgentActivity","id":"call_10","kind":"interacted","agent_thread_id":"` + childID + `","agent_path":"/root/helper"}`,
		`{"type":"SubAgentActivity","id":"item_11","kind":"completed","agent_path":"/root/helper"}`,
		`{"type":"SubAgentActivity","id":"","kind":"started","agent_thread_id":"` + childID + `"}`,
		`{"type":"SubAgentActivity","id":"call_9","kind":"started"}`,
	} {
		line := shown(item)
		if rec := convertIn("user", line); !wholeLine(rec, line) || rec.Tool != "" || rec.Child != "" {
			t.Fatalf("%s: %+v", item, rec)
		}
	}
}

// A thread a call started begins with copies of the starting thread's
// records. A copy is a step of the thread it was copied from, so here it is
// kept whole and read as nothing: no header, no turn, no item.
func TestConvertKeepsACopiedRecordWhole(t *testing.T) {
	child := codex.Source{Session: rootID, Thread: childID, Stream: childID, OwnFrom: 5}
	header := func(id, parent string) string {
		p := `{"session_id":"` + rootID + `","id":"` + id + `","base_instructions":{"text":"be useful"}`
		if parent != "" {
			p += `,"parent_thread_id":"` + parent + `"`
		}
		return envelope("session_meta", p+`}`)
	}
	aborted := envelope("event_msg", `{"type":"turn_aborted","turn_id":"`+turnID+`","reason":"interrupted"}`)
	lines := map[string]string{
		"the starting thread's header": header(rootID, ""),
		"the start of its turn":        envelope("event_msg", `{"type":"task_started","turn_id":"`+turnID+`"}`),
		"its message":                  item(`"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"hello"}]`),
		"a call it made":               item(`"type":"function_call","id":"fc_1","call_id":"call_1","name":"spawn_agent","arguments":"{}"`),
		"the end of its turn":          aborted,
	}
	for name, line := range lines {
		// Lines 2 to 5 lie before place 5 counted from 0.
		for _, ord := range []uint64{2, 5} {
			rec := codex.Convert(child, ord, 40, []byte(line))
			if !wholeLine(rec, line) {
				t.Fatalf("%s at line %d: not kept whole: %+v", name, ord, rec.Parts)
			}
			if rec.ID != "" || rec.Run != "" || rec.Tool != "" || rec.Child != "" || rec.StartedBy != "" || rec.Trigger != "" {
				t.Fatalf("%s at line %d: read as something: %+v", name, ord, rec)
			}
			if !reflect.DeepEqual(rec.Flags, []string{sessiondata.FlagSystemPrompt, sessiondata.FlagToolSchemas}) {
				t.Fatalf("%s at line %d: flags = %v", name, ord, rec.Flags)
			}
			if rec.Ord != ord || rec.Time != "2026-12-01T10:00:00.000Z" || rec.Bytes != len(line) {
				t.Fatalf("%s at line %d: ord=%d time=%q bytes=%d", name, ord, rec.Ord, rec.Time, rec.Bytes)
			}
		}
	}

	// The first line is the thread's own header, and line 6 is the first of
	// its own records. Both are read.
	if rec := codex.Convert(child, 1, 0, []byte(header(childID, rootID))); rec.StartedBy != "main" {
		t.Fatalf("the thread's own header: started by %q", rec.StartedBy)
	}
	if rec := codex.Convert(child, 6, 40, []byte(aborted)); wholeLine(rec, aborted) || rec.Run != turnID {
		t.Fatalf("the thread's own record: run=%q parts=%v", rec.Run, kinds(rec))
	}
	// A thread whose header names no such place holds no copy.
	plain := codex.Source{Session: rootID, Thread: childID, Stream: childID}
	if rec := codex.Convert(plain, 2, 40, []byte(aborted)); wholeLine(rec, aborted) || rec.Run != turnID {
		t.Fatalf("a thread with no copies: run=%q parts=%v", rec.Run, kinds(rec))
	}
}

// The notice that a thread ended names the thread, in the thread that started
// it. It is the runtime saying a child finished, so it reports that child's
// stream, and it lies in the turn that was waiting.
func TestConvertTheNoticeThatAThreadEnded(t *testing.T) {
	for name, c := range map[string]struct {
		item  string
		texts []string
	}{
		"with the agent's path": {`{"type":"SubAgentActivity","id":"subagent-completed-1","kind":"completed","model":null,` +
			`"agent_thread_id":"` + childID + `","agent_path":"/root/helper"}`, []string{"/root/helper", "completed"}},
		"with no path": {`{"type":"SubAgentActivity","id":"subagent-completed-1","kind":"completed","agent_thread_id":"` + childID + `"}`,
			[]string{"completed"}},
	} {
		for _, origin := range []string{"user", "subagent"} {
			rec := convertIn(origin, shown(c.item))
			if rec.ID != "subagent-completed-1" || rec.Child != childID || rec.Tool != "" || rec.Run != turnID || rec.Trigger != model.TriggerNotification ||
				rec.From != sessiondata.FromRuntime || len(rec.Flags) != 0 {
				t.Fatalf("%s, origin %q: %+v", name, origin, rec)
			}
			var texts []string
			for _, p := range rec.Parts {
				if p.Kind == sessiondata.PartText {
					texts = append(texts, p.Text)
				}
			}
			if !reflect.DeepEqual(texts, c.texts) || rec.Parts[len(rec.Parts)-1].Kind != sessiondata.PartData {
				t.Fatalf("%s: texts %q, kinds %v", name, texts, kinds(rec))
			}
		}
	}
}

// A note one agent sent another is put into the context of the thread that
// receives it. Its text is a step. A piece only the provider can read is not
// landed, and its size is kept.
func TestConvertANoteBetweenAgents(t *testing.T) {
	answerLine := item(`"type":"agent_message","id":"am_1","author":"/root/helper","recipient":"/root",` +
		`"content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER\nPayload:\n7"}]`)
	// The thread's header names the path of each thread this one started.
	// A note from one of them reports that thread's stream.
	starter := codex.Source{Session: rootID, Thread: rootID, Stream: "main", Started: map[string]string{"/root/helper": childID}}
	reported := codex.Convert(starter, 3, 40, []byte(answerLine))
	if reported.Trigger != model.TriggerNotification || reported.Child != childID || len(reported.Flags) != 0 ||
		reported.ID != "am_1" || reported.Run != turnID || reported.From != sessiondata.FromRuntime ||
		!reflect.DeepEqual(kinds(reported), []sessiondata.PartKind{sessiondata.PartText}) {
		t.Fatalf("the answer of a started thread: %+v", reported)
	}
	// What it sends while it works is not what it produced. Codex keeps its
	// words from any reader, and its text still says who sent it. The word is
	// read at the head alone: a payload can hold any words.
	for name, content := range map[string]string{
		"a message sent at work": `[{"type":"input_text","text":"Message Type: MESSAGE\nTask name: /root\nSender: /root/helper\nPayload:\n"},{"type":"encrypted_content","encrypted_content":"gAAAAABexample"}]`,
		"a message that quotes":  `[{"type":"input_text","text":"Message Type: MESSAGE\nPayload:\nMessage Type: FINAL_ANSWER\n7"}]`,
		"a word never measured":  `[{"type":"input_text","text":"Message Type: OTHER\nPayload:\n7"}]`,
		"no head at all":         `[{"type":"input_text","text":"7"}]`,
	} {
		rec := codex.Convert(starter, 3, 40, []byte(item(`"type":"agent_message","id":"am_4","author":"/root/helper","recipient":"/root","content":`+content)))
		if rec.Trigger != "" || rec.Child != "" || !reflect.DeepEqual(rec.Flags, []string{"injected"}) || rec.ID != "am_4" {
			t.Fatalf("%s was read as the answer: %+v", name, rec)
		}
	}
	// With no header that names the author, the note joins nothing.
	answer := convert(answerLine)
	if answer.ID != "am_1" || answer.Run != turnID || answer.From != sessiondata.FromRuntime ||
		answer.Trigger != "" || answer.Child != "" ||
		!reflect.DeepEqual(answer.Flags, []string{"injected"}) || len(answer.Dropped) != 0 ||
		!reflect.DeepEqual(kinds(answer), []sessiondata.PartKind{sessiondata.PartText}) ||
		answer.Parts[0].Text != "Message Type: FINAL_ANSWER\nPayload:\n7" {
		t.Fatalf("the answer: %+v", answer)
	}
	task := convert(item(`"type":"agent_message","id":"am_2","author":"/root","recipient":"/root/helper",` +
		`"content":[{"type":"input_text","text":"Message Type: NEW_TASK\nPayload:\n"},{"type":"encrypted_content","encrypted_content":"gAAAAABexample"}]`))
	if !reflect.DeepEqual(task.Flags, []string{"injected"}) || task.Child != "" ||
		!reflect.DeepEqual(kinds(task), []sessiondata.PartKind{sessiondata.PartText}) || len(task.Dropped) != 1 ||
		task.Dropped[0].Bytes != len("gAAAAABexample") || task.Dropped[0].Why != sessiondata.WhyProviderEncrypted {
		t.Fatalf("the task: parts %v, dropped %+v", kinds(task), task.Dropped)
	}
	// A note with nothing a reader can read is kept whole, and is no step.
	for name, content := range map[string]string{
		"only what the provider can read": `[{"type":"encrypted_content","encrypted_content":"gAAAAABexample"}]`,
		"a piece of another type":         `[{"type":"input_image","image_url":"data:image/png;base64,aGk="}]`,
		"no list":                         `"text"`,
	} {
		line := item(`"type":"agent_message","id":"am_3","author":"/root","recipient":"/root/helper","content":` + content)
		if rec := convert(line); !wholeLine(rec, line) || rec.ID != "" || len(rec.Dropped) != 0 {
			t.Fatalf("%s: %+v", name, rec)
		}
	}
}

// The call that starts a thread is answered with the task's name and nothing
// else. That says the thread was started, and is not what the thread
// produced.
func TestConvertAResultThatOnlySaysAThreadStarted(t *testing.T) {
	rec := convert(item(`"type":"function_call_output","id":"out_1","call_id":"call_9","output":"{\"task_name\":\"/root/helper\"}"`))
	if !reflect.DeepEqual(rec.Flags, []string{"launch_ack"}) {
		t.Fatalf("flags=%v, want launch_ack", rec.Flags)
	}
	if p := rec.Parts[0]; p.Kind != sessiondata.PartResult || p.Of != "call_9" || p.Text != `{"task_name":"/root/helper"}` {
		t.Fatalf("it is still the call's result: %+v", p)
	}
	// Codex adds the agent's nickname when a person turns
	// hide_spawn_agent_metadata off. It is null for an agent that has none.
	for _, output := range []string{
		`"{\"task_name\":\"/root/helper\",\"nickname\":\"Ada\"}"`,
		`"{\"task_name\":\"/root/helper\",\"nickname\":null}"`,
	} {
		rec := convert(item(`"type":"function_call_output","id":"out_3","call_id":"call_9","output":` + output))
		if !reflect.DeepEqual(rec.Flags, []string{"launch_ack"}) {
			t.Fatalf("output %s: flags=%v, want launch_ack", output, rec.Flags)
		}
	}
	for _, output := range []string{
		`"{\"task_name\":\"/root/helper\",\"status\":\"done\"}"`,
		`"{\"task_name\":\"/root/helper\",\"nickname\":\"Ada\",\"status\":\"done\"}"`,
		`"{\"nickname\":\"Ada\"}"`,
		`"{\"agent_id\":\"0199\",\"nickname\":\"Ada\"}"`,
		`"{\"status\":\"done\"}"`,
		`"task_name"`,
		`"done"`,
		`[{"type":"input_text","text":"{\"task_name\":\"x\"}"}]`,
	} {
		rec := convert(item(`"type":"function_call_output","id":"out_2","call_id":"call_1","output":` + output))
		if len(rec.Flags) != 0 {
			t.Fatalf("output %s was given flags: %v", output, rec.Flags)
		}
	}
}

// A turn an error ended is reported as a turn that completed, with the error
// beside its measure. It is marked, or it reads as a turn that finished.
func TestConvertATurnAnErrorEnded(t *testing.T) {
	rec := convert(envelope("event_msg", `{"type":"task_complete","turn_id":"`+turnID+`","duration_ms":900,`+
		`"error":{"message":"made up","codex_error_info":"server_overloaded"}}`))
	if !reflect.DeepEqual(rec.Flags, []string{"turn_duration", "error"}) || rec.Run != turnID {
		t.Fatalf("flags=%v run=%q", rec.Flags, rec.Run)
	}
	// The measure stays first, the error's words are the step's, and the
	// event is kept whole beside them.
	if !reflect.DeepEqual(kinds(rec), []sessiondata.PartKind{sessiondata.PartData, sessiondata.PartText, sessiondata.PartData}) ||
		string(rec.Parts[0].Data) != `{"durationMs":900}` || rec.Text() != "made up" {
		t.Fatalf("parts: %+v", rec.Parts)
	}
	// An error that says nothing in words is a step with none.
	for _, shape := range []string{`"overloaded"`, `{"code":7}`, `{"message":{"a":1}}`, `{"message":"  "}`} {
		rec := convert(envelope("event_msg", `{"type":"task_complete","turn_id":"`+turnID+`","duration_ms":900,"error":`+shape+`}`))
		if !reflect.DeepEqual(rec.Flags, []string{"turn_duration", "error"}) || rec.Text() != "" {
			t.Fatalf("error %s: flags=%v text=%q", shape, rec.Flags, rec.Text())
		}
	}
	for _, none := range []string{``, `,"error":null`, `,"error":{}`} {
		rec := convert(envelope("event_msg", `{"type":"task_complete","turn_id":"`+turnID+`","duration_ms":900`+none+`}`))
		if !reflect.DeepEqual(rec.Flags, []string{"turn_duration"}) {
			t.Fatalf("with %q: flags=%v", none, rec.Flags)
		}
	}
}

// Whatever a line holds, its record keeps something of it. A record with no
// part would keep nothing of its line.
func TestConvertKeepsSomethingOfAnyLine(t *testing.T) {
	for _, line := range []string{
		``, `null`, `[]`, `7`, `"x"`, `{`, `{"type":"event_msg"}`,
		envelope("event_msg", `null`), envelope("event_msg", `[]`), envelope("event_msg", `{"type":"item_completed","item":7}`),
		envelope("event_msg", `{"type":"task_complete","turn_id":1,"duration_ms":{}}`),
		envelope("response_item", `{"type":"message","role":"assistant"}`),
		envelope("response_item", `{"type":"message","role":"assistant","content":[]}`),
		envelope("response_item", `{"type":"message","role":"assistant","content":"x"}`),
		envelope("response_item", `{"type":"reasoning","summary":{},"content":[1],"encrypted_content":5}`),
		envelope("response_item", `{"type":"function_call","call_id":"c","arguments":7}`),
		envelope("response_item", `{"type":"function_call_output","call_id":"c","output":{"a":1}}`),
		envelope("token_usage_record", `{"usage":[1]}`), envelope("turn_context", `{"collaboration_mode":3}`),
		shown(`{"type":"UserMessage","id":"a"}`), shown(`{"type":"UserMessage","id":"a","content":[]}`),
		shown(`{"type":"UserMessage","id":"a","content":{}}`),
	} {
		rec := convertIn("user", line)
		if len(rec.Parts) == 0 || rec.Bytes != len(line) {
			t.Errorf("%s: parts=%d bytes=%d", line, len(rec.Parts), rec.Bytes)
		}
	}
	// A message and an input with nothing in them are still the model's and
	// the person's, and keep what the line held.
	empty := convert(item(`"type":"message","id":"msg_9","role":"assistant","content":[]`))
	if empty.From != sessiondata.FromAgent || empty.ID != "msg_9" || !wholeLine(empty, item(`"type":"message","id":"msg_9","role":"assistant","content":[]`)) {
		t.Fatalf("an empty message: %+v", empty)
	}
}

// What is not described yet is kept whole, and a reader may withhold it: it
// can hold a prompt or the tools' schemas.
func TestConvertKeepsWhatItDoesNotDescribe(t *testing.T) {
	withheld := []string{sessiondata.FlagSystemPrompt, sessiondata.FlagToolSchemas}
	noticed := append([]string{"notice"}, withheld...)
	for name, c := range map[string]struct {
		line  string
		flags []string
	}{
		"a user message":      {item(`"type":"message","id":"msg_1","role":"user","content":[{"type":"input_text","text":"hello"}]`), withheld},
		"a developer message": {item(`"type":"message","id":"msg_2","role":"developer","content":[{"type":"input_text","text":"rules"}]`), withheld},
		"a result of no call": {item(`"type":"function_call_output","id":"out_1","name":"open_page","namespace":"agent","output":"x"`), withheld},
		"a compaction":        {envelope("compacted", `{"message":"","replacement_history":[],"window_number":2}`), withheld},
		"the workspace":       {envelope("world_state", `{"full":true,"state":{}}`), withheld},
		"an agent's note":     {item(`"type":"agent_message","id":"am_1","author":"/root","recipient":"/root/a","content":[]`), withheld},
		"what was shown":      {envelope("event_msg", `{"type":"item_completed","item":{"type":"AgentMessage"}}`), withheld},
		"a review's response": {envelope("event_msg", `{"type":"raw_response_completed","response_id":"resp_1","guardian":{"model":"m","parent_turn_id":"turn_1","incomplete_error":false},"token_usage":{"total_tokens":1},"usage_metadata":null}`), withheld},
		"a new record type":   {envelope("something_new", `{"a":1}`), noticed},
		"a new item":          {item(`"type":"something_new","id":"x_1"`), noticed},
		"a new event":         {envelope("event_msg", `{"type":"something_new"}`), noticed},
		"no payload":          {`{"timestamp":"2026-12-01T10:00:00.000Z","type":"response_item"}`, noticed},
	} {
		rec := convert(c.line)
		if !wholeLine(rec, c.line) {
			t.Errorf("%s: the line was not kept whole: %+v", name, rec.Parts)
		}
		if !reflect.DeepEqual(rec.Flags, c.flags) {
			t.Errorf("%s: flags = %v, want %v", name, rec.Flags, c.flags)
		}
		// Nothing is known of such a record but that the runtime wrote it.
		if rec.From != sessiondata.FromRuntime || rec.ID != "" || rec.Run != "" {
			t.Errorf("%s: record = %+v", name, rec)
		}
	}

	line := `{"timestamp":"2026-12-01T10:00:00.000Z","type":"respon`
	rec := convert(line)
	if !wholeLine(rec, line) || !reflect.DeepEqual(rec.Flags, withheld) || rec.Time != "" {
		t.Fatalf("a line that is not JSON: %+v", rec)
	}
}
