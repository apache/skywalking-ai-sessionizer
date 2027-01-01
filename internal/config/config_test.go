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

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The asz.yaml at the repository root claims to be the built-in defaults
// written out. This holds it to that claim: a default changed in one place
// and not the other fails here rather than surprising someone who edited
// the file and saw nothing change.
func TestRepoConfigMatchesDefaults(t *testing.T) {
	got, err := Load(filepath.Join("..", "..", "asz.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	// A list written as [] in YAML decodes as an empty slice while the
	// compiled default leaves it nil. Both mean "no entries".
	for _, c := range []*Config{got, want} {
		for i := range c.Adapters {
			if len(c.Adapters[i].Include) == 0 {
				c.Adapters[i].Include = nil
			}
			if len(c.Adapters[i].Exclude) == 0 {
				c.Adapters[i].Exclude = nil
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("asz.yaml differs from Default()\n got: %+v\nwant: %+v", got, want)
	}
}

// Nothing in the file may be left to the merge: every value has to be
// present, or the file stops being documentation of the defaults.
//
// Loading supplies the defaults, so a loaded configuration cannot say
// whether a key was written. The file is read as a document and its keys are
// held against the configuration's own, section by section. An adapter entry
// is held to the keys every entry carries, its name and its switch, since a
// receiver and a local adapter spell out different settings.
func TestRepoConfigSpellsOutEveryValue(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "asz.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		t.Fatal("asz.yaml is not one mapping")
	}
	var missing []string
	keysWritten(reflect.TypeOf(Config{}), doc.Content[0], "", &missing)
	if len(missing) > 0 {
		t.Fatalf("asz.yaml leaves these to the defaults, and a reader who edits the file would see nothing change: %v", missing)
	}
	got, err := Load(filepath.Join("..", "..", "asz.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Adapters) != 6 {
		t.Fatalf("adapters: got %d, want the local adapter, the receiver, the changes adapter, the provider adapter, the Kiro adapter and the Codex adapter", len(got.Adapters))
	}
	for _, a := range got.Adapters {
		if a.Collector.Mode == "" || a.Collector.Interval == 0 || a.Collector.MaxDeltaBytes == 0 {
			t.Fatalf("%s: collector values not spelled out: %+v", a.Name, a.Collector)
		}
	}
}

// The receiver adapter needs an address. Without one it could not start,
// and the file is refused when it loads, with an error that names the
// setting, rather than when the listener starts.
func TestReceiverNeedsAnAddress(t *testing.T) {
	cfg := Default()
	i := slices.IndexFunc(cfg.Adapters, func(a Adapter) bool { return a.Name == AdapterLangSmithIngest })
	if i < 0 {
		t.Fatal("the defaults list no receiver")
	}
	cfg.Adapters[i].Enabled = true
	cfg.Adapters[i].Listen = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("a receiver without listen was accepted")
	}
	cfg.Adapters[i].Listen = "127.0.0.1:1985"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a receiver with an address must be accepted: %v", err)
	}
}

// A configuration written for 0.5.0 names the receiver for Claude Code's
// exporter, with its address. asz no longer has it, and the file must still
// load, so a collector that was running goes on running.
func TestARemovedReceiverStillLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	body := "adapters:\n" +
		"  - name: claude-code-local\n    enabled: true\n" +
		"  - name: claude-code-otlp\n    enabled: true\n    listen: 127.0.0.1:4317\n    metrics: true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a 0.5.0 configuration is refused: %v", err)
	}
	if cfg.Adapters[1].Name != RemovedClaudeCodeOTLP {
		t.Fatalf("the second adapter is %q", cfg.Adapters[1].Name)
	}

	// The receiver was off unless turned on. An entry with no enabled key
	// stays off, as it was.
	var bare Adapter
	if err := yaml.Unmarshal([]byte("name: claude-code-otlp\nlisten: 127.0.0.1:4317\n"), &bare); err != nil {
		t.Fatal(err)
	}
	if bare.Enabled {
		t.Fatal("an entry with no enabled key is on; in 0.5.0 it was off")
	}
}

// Metrics are one section for the root, read as written, false included.
// A section left out derives every metric with a look-back of three days.
func TestMetricsAreOneSectionForTheRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	load := func(body string) (*Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load("parse:\n  max_round_bytes: 1048576\n")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := cfg.Metrics.LookbackDuration(); !cfg.Metrics.On() || err != nil || d != 72*time.Hour {
		t.Fatalf("a file without a metrics section: on=%v look-back %s %v, want on and 72h", cfg.Metrics.On(), d, err)
	}
	// A section built in code, with nothing set, is the same.
	if d, err := (Metrics{}).LookbackDuration(); !(Metrics{}).On() || err != nil || d != 72*time.Hour {
		t.Fatalf("an empty metrics section: look-back %s %v, want on and 72h", d, err)
	}
	if cfg, err = load("metrics:\n  enabled: false\n"); err != nil || cfg.Metrics.On() {
		t.Fatalf("enabled: false was not read: %v", err)
	}
	for body, want := range map[string]time.Duration{
		"metrics:\n  lookback: 3d\n":   72 * time.Hour,
		"metrics:\n  lookback: 6h\n":   6 * time.Hour,
		"metrics:\n  lookback: none\n": 0,
	} {
		cfg, err := load(body)
		if err != nil {
			t.Fatal(err)
		}
		if d, err := cfg.Metrics.LookbackDuration(); err != nil || d != want {
			t.Fatalf("%q: look-back %s %v, want %s", body, d, err, want)
		}
	}
	if _, err := load("metrics:\n  lookback: soon\n"); err == nil {
		t.Fatal("a look-back that is not a duration was accepted")
	}
}

// The two switches of a push are read as written, false included, and a
// push with both off is refused.
func TestPushSwitchesAreReadAsWritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "asz.yaml")
	if err := os.WriteFile(path, []byte("export:\n  otlp:\n    logs: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Export.OTLP.SendLogs() || !cfg.Export.OTLP.SendMetrics() {
		t.Fatalf("logs: false was not read: logs=%v metrics=%v", cfg.Export.OTLP.SendLogs(), cfg.Export.OTLP.SendMetrics())
	}
	if err := os.WriteFile(path, []byte("export:\n  otlp:\n    logs: false\n    metrics: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("both switches off was accepted")
	}
}

// TestAnOldAdapterNameStillGetsItsDefaults.
//
// An adapter that was renamed answers to both names. The defaults were found
// by literal name, so a configuration written before the rename got none of
// them - including the exclusion that keeps the tool's own sessions out of a
// person's conversations. Nothing failed; the setting was simply gone.
func TestAnOldAdapterNameStillGetsItsDefaults(t *testing.T) {
	var current, old Adapter
	if err := yaml.Unmarshal([]byte("name: changes\n"), &current); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte("name: claude-code-changes\n"), &old); err != nil {
		t.Fatal(err)
	}
	if len(current.Exclude) == 0 {
		t.Fatal("the current name has no default exclusions, so this test proves nothing")
	}
	if len(old.Exclude) != len(current.Exclude) {
		t.Fatalf("the old name got %v, the current name %v", old.Exclude, current.Exclude)
	}
	if old.Name != "claude-code-changes" {
		t.Errorf("the name was rewritten to %q; a configuration says what it says", old.Name)
	}
}

// TestProviderBodiesIsASettingOfTheReceiverAlone.
//
// The langsmith-ingest receiver lands what each call was sent unless told
// not to, and no other adapter takes the setting: Claude Code's bodies come
// through their own adapter. A collector test that sets the flag on the
// collector directly cannot show that the setting reaches it, so this holds
// the configuration side.
func TestProviderBodiesIsASettingOfTheReceiverAlone(t *testing.T) {
	for _, a := range Default().Adapters {
		if a.Name == AdapterLangSmithIngest && !a.ProviderBodies {
			t.Error("the receiver does not land bodies by default")
		}
		if a.Name != AdapterLangSmithIngest && a.ProviderBodies {
			t.Errorf("%s takes provider_bodies by default", a.Name)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "asz.yaml")
	if err := os.WriteFile(path, []byte("storage:\n  root: "+dir+"\nadapters:\n  - name: langsmith-ingest\n    enabled: true\n    listen: 127.0.0.1:0\n    provider_bodies: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range cfg.Adapters {
		if a.Name == AdapterLangSmithIngest && a.ProviderBodies {
			t.Error("provider_bodies: false was read as true")
		}
	}
	if err := os.WriteFile(path, []byte("storage:\n  root: "+dir+"\nadapters:\n  - name: langsmith-ingest\n    enabled: true\n    listen: 127.0.0.1:0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range cfg.Adapters {
		if a.Name == AdapterLangSmithIngest && !a.ProviderBodies {
			t.Error("a receiver entry that says nothing about provider_bodies lost the default")
		}
	}
	if err := os.WriteFile(path, []byte("storage:\n  root: "+dir+"\nadapters:\n  - name: claude-code-local\n    provider_bodies: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("another adapter was allowed provider_bodies")
	}
}

// keysWritten walks a configuration type's yaml keys against a mapping node
// and collects every key the node does not carry. A nested section is
// walked; a list of adapters is held to name and enabled per entry.
func keysWritten(typ reflect.Type, node *yaml.Node, prefix string, missing *[]string) {
	keys := map[string]*yaml.Node{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keys[node.Content[i].Value] = node.Content[i+1]
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		child, ok := keys[tag]
		if !ok {
			*missing = append(*missing, prefix+tag)
			continue
		}
		path := prefix + tag
		switch {
		case f.Type.Kind() == reflect.Struct && child.Kind == yaml.MappingNode:
			keysWritten(f.Type, child, path+".", missing)
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Struct && child.Kind == yaml.SequenceNode:
			for j, el := range child.Content {
				at := fmt.Sprintf("%s[%d]", path, j)
				if must, ok := entryKeys[path]; ok {
					mustCarry(el, at, must, missing)
					continue
				}
				keysWritten(f.Type.Elem(), el, at+".", missing)
			}
		case f.Type.Kind() == reflect.Map && f.Type.Elem().Kind() == reflect.Struct && child.Kind == yaml.MappingNode:
			for j := 0; j+1 < len(child.Content); j += 2 {
				at := path + "." + child.Content[j].Value
				if must, ok := entryKeys[path]; ok {
					mustCarry(child.Content[j+1], at, must, missing)
					continue
				}
				keysWritten(f.Type.Elem(), child.Content[j+1], at+".", missing)
			}
		}
	}
}

// entryKeys names the keys every entry of a list must carry, for the lists
// whose entries spell out different settings: a receiver and a local adapter,
// an agent CLI and an API. Every other list's entries spell out every key.
var entryKeys = map[string][]string{
	"adapters":         {"name", "enabled"},
	"judge.evaluators": {"kind", "program"},
}

func mustCarry(el *yaml.Node, at string, must []string, missing *[]string) {
	for _, key := range must {
		found := false
		for k := 0; k+1 < len(el.Content); k += 2 {
			found = found || el.Content[k].Value == key
		}
		if !found {
			*missing = append(*missing, at+"."+key)
		}
	}
}

// TestSeveralChangeRecordersAreOneAdapterEach.
//
// A machine can run Claude Code's plugin and a LangChain shim at once, each
// writing its own directory, so the changes adapter may be named once per
// directory. Two entries reading one directory would land it twice, and the
// adapter's old name is the same adapter, so both are refused - before, the
// second silently replaced the first. Every other adapter is one entry.
func TestSeveralChangeRecordersAreOneAdapterEach(t *testing.T) {
	once := Collector{Mode: ModeOnce, Interval: time.Minute, MaxDeltaBytes: 1 << 20}
	cfg := Default()
	cfg.Adapters = append(cfg.Adapters, Adapter{Name: AdapterChanges, Enabled: true, SourceRoot: "/var/lib/asz/changes", Collector: once})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a second changes entry with a directory of its own was refused: %v", err)
	}
	cfg.Adapters = append(cfg.Adapters, Adapter{Name: AdapterClaudeCodeChanges, Enabled: true, SourceRoot: "/var/lib/asz/changes", Collector: once})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "both read") {
		t.Fatalf("two entries reading one directory were accepted: %v", err)
	}
	cfg = Default()
	cfg.Adapters = append(cfg.Adapters, Adapter{Name: AdapterClaudeCodeChanges, Enabled: true, Collector: once})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "both read") {
		t.Fatalf("the old name beside the default entry, both reading Claude Code's directory, was accepted: %v", err)
	}
	cfg = Default()
	cfg.Adapters = append(cfg.Adapters, Adapter{Name: AdapterClaudeCodeLocal, Enabled: true, Collector: once})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("a second local adapter was accepted: %v", err)
	}
}

// The view section says what a reader is kept from, so a key it does not have
// is refused rather than ignored. A hide reaches view by its own key, an
// alias or a merge key, and only the first document of the file is read.
func TestAMistakenViewKeyIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"hide in the view section", "view:\n  hide: [system_prompt]\n", true},
		{"an empty view section", "view:\n", true},
		{"no view section", "storage:\n  root: ./data\n", true},
		{"a misspelled key", "view:\n  hidden: [system_prompt]\n", false},
		{"a name the view cannot withhold", "view:\n  hide: [finished]\n", false},
		{"view from an anchor kept at the top level", "x: &v {hide: [system_prompt]}\nview: *v\n", true},
		{"a list kept at the top level for view", "hide: &h [system_prompt]\nview: {hide: *h}\n", true},
		{"a misspelled key through an alias", "x: &v {hidden: [system_prompt]}\nview: *v\n", false},
		{"hide merged into view", "x: &h {hide: [system_prompt]}\nview: {<<: *h}\n", true},
		{"view merged in at the top level", "<<: {view: {hide: [system_prompt]}}\n", true},
		{"a second document", "storage:\n  root: ./data\n---\nview:\n  hide: [system_prompt]\n", false},
		{"a first document left empty", "---\n---\nview:\n  hide: [system_prompt]\n", false},
		{"a document marker at the end", "view:\n  hide: [system_prompt]\n---\n", true},
		{"hide_override in the view section", "view:\n  hide: [system_prompt]\n  hide_override: true\n", true},
		{"a misspelled hide_override", "view:\n  hide_overide: true\n", false},
	} {
		path := filepath.Join(t.TempDir(), "asz.yaml")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if (err == nil) != tc.ok {
			t.Errorf("%s: error %v, want ok %v", tc.name, err, tc.ok)
			continue
		}
		// Every file that loads with a hide withholds what it says, and lets
		// a request replace it only when it says so.
		if err == nil && strings.Contains(tc.body, "system_prompt") && !slices.Contains(cfg.View.Hide, "system_prompt") {
			t.Errorf("%s: loaded with hide %v, want system_prompt withheld", tc.name, cfg.View.Hide)
		}
		if err == nil && cfg.View.HideOverride != strings.Contains(tc.body, "hide_override: true") {
			t.Errorf("%s: loaded with hide_override %v", tc.name, cfg.View.HideOverride)
		}
	}
}

// Keys outside view are read as they always were: a key the configuration
// does not have is ignored, a hide among them included, and a mapping that
// is free to hold any key may hold one named hide. What they set is checked,
// not only that the file loads.
func TestKeysOutsideViewAreReadAsBefore(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		check      func(*Config) bool
	}{
		{"a key the configuration does not have", "version: 1\nstorage: {root: /a}\n", func(c *Config) bool { return c.Storage.Root == "/a" }},
		{"a section spelled in capitals", "Storage:\n  root: /elsewhere\n", func(c *Config) bool { return c.Storage.Root == Default().Storage.Root }},
		{"a section merged from an anchor", "base: &b\n  root: /b\nstorage:\n  <<: *b\n", func(c *Config) bool { return c.Storage.Root == "/b" }},
		{"an anchor holding itself", "junk: &j [*j]\n", nil},
		{"headers named for hide", "export:\n  otlp:\n    headers:\n      hide: \"yes\"\n      x-hide-token: abc\n",
			func(c *Config) bool {
				return c.Export.OTLP.Headers["hide"] == "yes" && c.Export.OTLP.Headers["x-hide-token"] == "abc"
			}},
		{"a hide outside view", "hide: [system_prompt]\nstorage: {root: /e}\n", func(c *Config) bool { return c.Storage.Root == "/e" && len(c.View.Hide) == 0 }},
	} {
		path := filepath.Join(t.TempDir(), "asz.yaml")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if tc.check != nil && !tc.check(cfg) {
			t.Errorf("%s: loaded, but not as written: %+v", tc.name, cfg)
		}
	}
}

// A refusal names the key as spelled and its line, or the name view cannot
// withhold.
func TestARefusedViewKeySaysWhere(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"a key the view section does not have", "view:\n  hidden: [system_prompt]\n", "line 2: hidden is not a key of the view section"},
		{"a name the view cannot withhold", "view: {hide: [\"system_prompt,tool_schemas\"]}\n", `view.hide: "system_prompt,tool_schemas" is not a flag`},
	} {
		path := filepath.Join(t.TempDir(), "asz.yaml")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: the refusal is %v, want it to say %q", tc.name, err, tc.want)
		}
	}
}

// storage.retention is a section, read from the file as written: the
// duration given, off when the section or the key is left out or is -1, a
// value that is not a duration refused by the setting's whole name, and the
// single value it once was refused.
func TestRetentionIsReadFromTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	for body, want := range map[string]time.Duration{
		"storage:\n  retention:\n    metadata_only_after: 30d\n": 30 * 24 * time.Hour,
		"storage:\n  retention:\n    metadata_only_after: 72h\n": 72 * time.Hour,
		"storage:\n  retention:\n    metadata_only_after: -1\n":  0,
		"storage:\n  retention: {}\n":                            0,
		"storage:\n  root: ./elsewhere\n":                        0,
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if d, err := cfg.Storage.Retention.MetadataOnlyAfterDuration(); err != nil || d != want {
			t.Errorf("%q read as %v, %v; want %v", body, d, err, want)
		}
	}
	for body, says := range map[string]string{
		"storage:\n  retention:\n    metadata_only_after: soon\n": "storage.retention.metadata_only_after",
		"storage:\n  retention: -1\n":                             "storage.retention, which is a section",
		"storage:\n  retention: 30d\n":                            "storage.retention, which is a section",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q was taken, or refused without naming %s: %v", body, says, err)
		}
	}
}

// storage.retention.metadata_only_after keeps everything by default and for
// -1, takes a duration or a number of days, and refuses anything else,
// including zero, which would remove a conversation's content the moment it
// landed.
func TestMetadataOnlyAfterDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "-1": 0, " -1 ": 0, "72h": 72 * time.Hour, "30d": 30 * 24 * time.Hour,
		"90m": 90 * time.Minute, "106751d": 106751 * 24 * time.Hour} {
		if d, err := (Retention{MetadataOnlyAfter: in}).MetadataOnlyAfterDuration(); err != nil || d != want {
			t.Errorf("metadata_only_after %q is %v, %v; want %v", in, d, err, want)
		}
	}
	for _, in := range []string{"0", "0d", "-2", "-1h", "soon", "1x", "213504d", "99999999999d"} {
		if d, err := (Retention{MetadataOnlyAfter: in}).MetadataOnlyAfterDuration(); err == nil {
			t.Errorf("metadata_only_after %q was taken as %v", in, d)
		}
	}
	cfg := Default()
	cfg.Storage.Retention.MetadataOnlyAfter = "soon"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "storage.retention.metadata_only_after") {
		t.Fatalf("a configuration with metadata_only_after soon validates: %v", err)
	}
}

// The two levels are read together. retire_after is off when it is left out,
// is at least metadata_only_after, and needs it set; equal levels are the
// same however each is written. A value that is not a duration is refused by
// the setting's whole name, as metadata_only_after's is.
func TestTheTwoRetentionLevelsGoTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	section := func(metadataOnly, retire string) string {
		body := "storage:\n  retention:\n"
		if metadataOnly != "" {
			body += "    metadata_only_after: " + metadataOnly + "\n"
		}
		if retire != "" {
			body += "    retire_after: " + retire + "\n"
		}
		return body
	}
	day := 24 * time.Hour
	for _, c := range []struct {
		metadataOnly, retire string
		want                 [2]time.Duration
	}{
		{"-1", "-1", [2]time.Duration{0, 0}},
		{"", "", [2]time.Duration{0, 0}},
		{"30d", "", [2]time.Duration{30 * day, 0}},
		{"30d", "-1", [2]time.Duration{30 * day, 0}},
		{"30d", "90d", [2]time.Duration{30 * day, 90 * day}},
		{"30d", "720h", [2]time.Duration{30 * day, 30 * day}},
		{"720h", "30d", [2]time.Duration{30 * day, 30 * day}},
	} {
		body := section(c.metadataOnly, c.retire)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		metadataOnly, retire, err := cfg.Storage.Retention.Durations()
		if err != nil || metadataOnly != c.want[0] || retire != c.want[1] {
			t.Errorf("%q read as %v and %v, %v; want %v", body, metadataOnly, retire, err, c.want)
		}
	}
	for _, c := range []struct{ metadataOnly, retire, says string }{
		{"-1", "30d", "metadata_only_after is off"},
		{"", "30d", "metadata_only_after is off"},
		{"30d", "7d", "is shorter than metadata_only_after"},
		{"30d", "719h", "is shorter than metadata_only_after"},
		{"30d", "soon", "storage.retention.retire_after"},
		{"30d", "0", "storage.retention.retire_after"},
		{"30d", "-2", "storage.retention.retire_after"},
		{"30d", "99999999999d", "storage.retention.retire_after"},
	} {
		body := section(c.metadataOnly, c.retire)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%q was taken, or refused without saying %q: %v", body, c.says, err)
		}
	}
}

// A judge section is read: a file that names a price file, an API evaluator
// and a plan gets them, and keeps the default agent CLIs.
func TestTheJudgeSectionIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	body := "judge:\n  pricing: prices.yaml\n  timeout: 5m\n  evaluators:\n" +
		"    haiku:\n      kind: api\n      program: anthropic\n      model: claude-haiku-4-5\n" +
		"    codex:\n      kind: cli\n      program: codex\n      model: gpt-6-astra\n" +
		"  plan:\n    - stage: targets\n      evaluator: haiku\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	j := cfg.Judge
	if j.Pricing != "prices.yaml" || j.Timeout != "5m" || len(j.Plan) != 1 || j.Plan[0].Evaluator != "haiku" {
		t.Fatalf("judge %+v", j)
	}
	if j.Evaluators["haiku"].Model != "claude-haiku-4-5" || j.Evaluators["codex"].Model != "gpt-6-astra" || j.Evaluators["claude"].Program != "claude" {
		t.Fatalf("evaluators %+v", j.Evaluators)
	}
	if def := Default(); def.Judge.Evaluators["codex"].Model != "" {
		t.Fatal("loading changed the defaults")
	}
}

// Every judge setting a file sets is taken, a zero among them: read_bytes 0
// is no bound. A setting a run could not use is refused.
// An MCP fetch names one server, remote or local, and keeps no secret where
// provenance is kept: a remote server's URL holds none, a header asz sets
// itself cannot be replaced, and an argument is either kept as configured
// or read from the environment, never both.
func TestAnMCPFetchIsCheckedWhenRead(t *testing.T) {
	load := func(body string) (*Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "asz.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	entry := func(body string) string {
		return "judge:\n  references:\n    fetch:\n      - prefix: https://jira.example/browse/\n        mcp:\n" + body
	}
	cfg, err := load(entry("          url: https://mcp.example/v2/mcp\n          headers: {Authorization: ASZ_JIRA_AUTHORIZATION}\n" +
		"          tool: getJiraIssue\n          arguments: {issueIdOrKey: \"{rest}\", comment_limit: 100, update_history: false}\n" +
		"          arguments_env: {cloudId: ASZ_CLOUD}\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Judge.References.Fetch[0].MCP
	if m == nil || m.URL != "https://mcp.example/v2/mcp" || m.Headers["Authorization"] != "ASZ_JIRA_AUTHORIZATION" || m.Tool != "getJiraIssue" ||
		m.Arguments["issueIdOrKey"] != "{rest}" || m.Arguments["comment_limit"] != 100 || m.Arguments["update_history"] != false || m.ArgumentsEnv["cloudId"] != "ASZ_CLOUD" {
		t.Fatalf("mcp %+v", m)
	}
	if _, err := load(entry("          url: http://127.0.0.1:8000/mcp\n")); err != nil {
		t.Fatalf("a loopback server over http: %v", err)
	}
	for _, c := range []struct{ name, body, want string }{
		{"both a url and a command", "          url: https://mcp.example/\n          command: [x]\n", "exactly one of url and command"},
		{"plain http elsewhere", "          url: http://mcp.example/\n", "https, or http on a loopback address"},
		{"a user in the url", "          url: https://me:pw@mcp.example/\n", "no user, query or fragment"},
		{"a query in the url", "          url: https://mcp.example/?key=1\n", "no user, query or fragment"},
		{"a header asz sets", "          url: https://mcp.example/\n          headers: {mcp-session-id: X}\n", "asz sets mcp-session-id itself"},
		{"a parameter header", "          url: https://mcp.example/\n          headers: {Mcp-Param-Region: X}\n", "asz sets Mcp-Param-Region itself"},
		{"a header twice", "          url: https://mcp.example/\n          headers: {X-Key: A, x-key: B}\n", "twice"},
		{"an argument in both", "          url: https://mcp.example/\n          arguments: {key: a}\n          arguments_env: {key: B}\n", "in both"},
		{"headers to a local server", "          command: [srv]\n          headers: {X-Key: A}\n", "headers are for a remote server"},
		{"secret_env to a remote server", "          url: https://mcp.example/\n          secret_env: [A]\n", "secret_env is for a local server"},
	} {
		if _, err := load(entry(c.body)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	both := "judge:\n  references:\n    fetch:\n      - prefix: https://jira.example/browse/\n        command: [x]\n        mcp:\n          url: https://mcp.example/\n"
	if _, err := load(both); err == nil || !strings.Contains(err.Error(), "exactly one of command and mcp") {
		t.Errorf("a command and mcp: %v", err)
	}
}

func TestEveryJudgeSettingIsTaken(t *testing.T) {
	load := func(body string) (*Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "asz.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load("judge:\n  read_bytes: 0\n  mode: stream\n  single_bytes: 1000\n  chunk_bytes: 2000\n  concurrency: 1\n" +
		"  state_bytes: 3000\n  progress: 0s\n")
	if err != nil {
		t.Fatal(err)
	}
	j := cfg.Judge
	if j.ReadBytes != 0 || j.Mode != "stream" || j.SingleBytes != 1000 || j.ChunkBytes != 2000 || j.Concurrency != 1 ||
		j.StateBytes != 3000 || j.Progress != "0s" {
		t.Fatalf("judge %+v", j)
	}
	// What the file does not set keeps its default.
	cfg, _ = load("judge:\n  mode: single\n")
	if d := Default().Judge; cfg.Judge.ReadBytes != d.ReadBytes || cfg.Judge.Concurrency != d.Concurrency {
		t.Fatalf("judge %+v", cfg.Judge)
	}
	for _, body := range []string{"judge:\n  mode: fast\n", "judge:\n  concurrency: 0\n", "judge:\n  chunk_bytes: -1\n", "judge:\n  progress: soon\n",
		"judge:\n  references:\n    max_bytes: -1\n", "judge:\n  references:\n    timeout: soon\n", "judge:\n  references:\n    timeout: 0s\n",
		"judge:\n  references:\n    fetch:\n      - prefix: https://x/\n", "judge:\n  references:\n    fetch:\n      - command: [x]\n"} {
		if _, err := load(body); err == nil {
			t.Errorf("%q was taken", body)
		}
	}
	// How references are fetched is read, and what is not set keeps its
	// default.
	cfg, err = load("judge:\n  references:\n    max_bytes: 0\n    timeout: 2m\n    fetch:\n      - prefix: https://jira.example/browse/\n" +
		"        command: [jira-export, --markdown]\n        content_type: text/markdown\n")
	if err != nil {
		t.Fatal(err)
	}
	if r := cfg.Judge.References; r.MaxBytes != 0 || r.Timeout != "2m" || len(r.Fetch) != 1 || r.Fetch[0].Prefix != "https://jira.example/browse/" ||
		len(r.Fetch[0].Command) != 2 || r.Fetch[0].ContentType != "text/markdown" {
		t.Fatalf("references %+v", r)
	}
	cfg, _ = load("judge:\n  references:\n    timeout: 2m\n")
	if r, d := cfg.Judge.References, Default().Judge.References; r.MaxBytes != d.MaxBytes || len(r.Fetch) != 0 {
		t.Fatalf("references %+v", r)
	}
}

// The compression of a push is none unless the file says gzip, and a value
// the pusher does not know is refused when the file is read. Sent as it
// was, the person would believe the requests compressed.
func TestPushCompressionIsReadAndChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asz.yaml")
	for written, want := range map[string]string{"": "none", "    compression: none\n": "none", "    compression: gzip\n": "gzip"} {
		if err := os.WriteFile(path, []byte("export:\n  otlp:\n    endpoint: 127.0.0.1:11800\n"+written), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", written, err)
		}
		if cfg.Export.OTLP.Compression != want {
			t.Errorf("%q was read as %q, want %q", written, cfg.Export.OTLP.Compression, want)
		}
	}
	if err := os.WriteFile(path, []byte("export:\n  otlp:\n    compression: zstd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "export.otlp.compression") {
		t.Fatalf("an unknown compression was taken: %v", err)
	}
}
