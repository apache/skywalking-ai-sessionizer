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

// Command asz is the SkyWalking AI Sessionizer command-line interface.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/claudecode"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/langsmith"
	"github.com/apache/skywalking-ai-sessionizer/internal/config"
	"github.com/apache/skywalking-ai-sessionizer/internal/index"
	"github.com/apache/skywalking-ai-sessionizer/internal/metrics"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/verify"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

const usage = `asz - SkyWalking AI Sessionizer: conversation-level observability for long-lived AI agents

Usage:
  asz sources [-config FILE]        list discovered sessions and their sources
  asz collect [-config FILE] [-once]  the pipeline: land, parse, and send what the export block asks for
  asz index [-config FILE] [SESSION]  report what the derived index holds
  asz show [-config FILE] SESSION ID   resolve a record id or tool-use id to its payload
  asz parse [-config FILE] [SESSION]   assemble conversation structure into a round chain
  asz repack [-config FILE] DEST [SESSION]  re-cut landed files into DEST under the configured budget and build its chains
  asz conversation [-config FILE] [-json|-yaml] ID   fold a conversation's rounds and show the structure, or print the asz.view document
  asz server [-config FILE] [ADDR]     collect and serve in one process (default 127.0.0.1:8787)
  asz view [-config FILE] [ADDR]       serve an existing storage root as a page; changes no collected data
  asz push [-config FILE]              send a storage root to an OpenTelemetry logs receiver, in one pass
  asz measure [-config FILE] [-pricing FILE] [-json] ID   what a conversation's model calls consumed, per talk; calls no model
  asz judge ID ...                     judge a conversation: its targets, whether each was achieved, what the work was; see asz judge
  asz glossary                         what the runtime calls the things the model names
  asz verify [-config FILE] [SESSION]  check landed data and round chains are intact
  asz scenario build|check FILE ...    build a session from a scenario, or check one; see asz scenario
  asz token create [-file FILE] NAME   make a token for an asz server that serves pulls
  asz pull [-config FILE] REMOTE/CONVERSATION ...   copy conversations from asz servers to judge here; see asz pull
  asz version                          print the version

Flags:
  -config FILE   configuration file (default: ./asz.yaml when present, else built-in defaults)
  -once          one pipeline pass rather than the collector's interval (overrides collector.mode);
                 collect then exits, server goes on serving what that pass produced
  -terms MODE    name things as "unified" (default), "native", or "both"
  -json, -yaml   conversation: print the asz.view document instead of the summary
`

// positional holds the command's non-flag arguments, filled once flags parse.
// defaultConfig is read from the working directory when no -config is given.
const defaultConfig = "asz.yaml"

// version is set at build time from the tag or the commit. A binary built
// with plain go build says dev.
var version = "dev"

var positional []string

// termMode selects whose words to print: the model's, the runtime's, or both.
var termMode string

// docFormat is what asz conversation prints: "" for the summary, "json" or
// "yaml" for the asz.view document.
var docFormat string

// arg returns the nth positional argument, or "" when there is none.
func arg(n int) string {
	if n < len(positional) {
		return positional[n]
	}
	return ""
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	if cmd == "scenario" {
		os.Exit(cmdScenario(os.Args[2:]))
	}
	if cmd == "measure" {
		os.Exit(cmdMeasure(os.Args[2:]))
	}
	if cmd == "judge" {
		os.Exit(cmdJudge(os.Args[2:]))
	}
	if cmd == "token" {
		os.Exit(cmdToken(os.Args[2:]))
	}
	if cmd == "pull" {
		os.Exit(cmdPull(os.Args[2:]))
	}
	if cmd == "version" {
		fmt.Printf("asz %s (%s %s/%s)\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	once := fs.Bool("once", false, "single pass, then exit")
	terms := fs.String("terms", "unified", "name things in the `mode`: unified, native, or both")
	asJSON := fs.Bool("json", false, "conversation: print the asz.view document as JSON")
	asYAML := fs.Bool("yaml", false, "conversation: print the asz.view document as YAML")
	_ = fs.Parse(os.Args[2:])
	switch {
	case *asJSON && *asYAML:
		fatal(fmt.Errorf("-json and -yaml are one or the other"))
	case *asJSON:
		docFormat = "json"
	case *asYAML:
		docFormat = "yaml"
	}
	// Take the positional arguments from the flag set, not by scanning argv for
	// anything without a leading dash. A flag's VALUE has no leading dash either,
	// so scanning reads "-config asz.yaml" as the positional "asz.yaml".
	positional = fs.Args()
	termMode = *terms

	// A checkout carries asz.yaml with every default written out, so a
	// command run from its root reads that file rather than a copy of the
	// same values compiled in. An explicit -config always wins.
	if *cfgPath == "" {
		if _, err := os.Stat(defaultConfig); err == nil {
			*cfgPath = defaultConfig
		}
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal(err)
	}

	if err := admitCommand(cmd, cfg); err != nil {
		fatal(err)
	}
	defer releaseAdmission()

	var run func(*config.Config, config.Adapter, bool) error
	switch cmd {
	case "sources":
		run = cmdSources
	case "collect":
		// collect takes every local adapter; it is dispatched below.
		run = func(*config.Config, config.Adapter, bool) error { return nil }
	case "index":
		run = cmdIndex
	case "show":
		run = cmdShow
	case "parse":
		run = cmdParse
	case "repack":
		run = cmdRepack
	case "conversation":
		run = cmdConversation
	case "glossary":
		run = cmdGlossary
	case "view", "server":
		// Both take every local adapter; they are dispatched below.
		run = func(*config.Config, config.Adapter, bool) error { return nil }
	case "push":
		run = cmdPush
	case "verify":
		run = cmdVerify
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	// The receiver adapter listens beside whatever else the command does.
	// Only the two that write for as long as the process runs host it:
	// collect and server. A receiver lands what it is sent, and asz view
	// changes no collected data.
	var local []config.Adapter
	for _, ad := range cfg.Adapters {
		if !ad.Enabled {
			continue
		}
		switch ad.Name {
		case config.AdapterClaudeCodeLocal, config.AdapterChanges, config.AdapterClaudeCodeChanges,
			config.AdapterClaudeCodeProvider, config.AdapterKiroLocal, config.AdapterCodexLocal:
			local = append(local, ad)
		case config.RemovedClaudeCodeOTLP:
			fmt.Fprintf(os.Stderr, "skipping %q: asz no longer receives Claude Code's exporter; point the exporter at the receiver that reads it, such as the SkyWalking OAP\n", ad.Name)
		case config.AdapterLangSmithIngest:
			if cmd != "collect" && cmd != "server" {
				continue
			}
			if *once {
				fmt.Fprintf(os.Stderr, "%s: the receiver runs in watch mode only; not started with -once\n", ad.Name)
				continue
			}
			if err := startLangSmith(cfg, ad); err != nil {
				fatal(err)
			}
			// What it accepts becomes landed Session Data, which has to be
			// parsed and served like anything else. So it joins the adapters
			// a pass reads, and a root fed by it alone is a whole pipeline.
			local = append(local, ad)
		default:
			fmt.Fprintf(os.Stderr, "skipping unknown adapter %q\n", ad.Name)
		}
	}
	// sources is the local adapter's own, one line per adapter. collect and
	// server take every local adapter at once, because one pipeline pass
	// reads them all. Every other command reads or sends the root and runs
	// once, with the local adapter's settings when one is enabled and the
	// defaults otherwise, so a root fed by the receiver alone can still be
	// parsed, verified and pushed.
	switch cmd {
	case "sources":
		local = withoutReceivers(local)
		if len(local) == 0 {
			fatal(fmt.Errorf("%s: no enabled %s, %s, %s, %s or %s adapter", cmd, config.AdapterClaudeCodeLocal, config.AdapterChanges, config.AdapterClaudeCodeProvider, config.AdapterKiroLocal, config.AdapterCodexLocal))
		}
		for _, ad := range local {
			if err := run(cfg, ad, *once); err != nil {
				fatal(err)
			}
		}
	case "collect":
		if len(local) == 0 {
			fatal(fmt.Errorf("%s: no enabled adapter", cmd))
		}
		if err := cmdCollect(cfg, local, *once); err != nil {
			fatal(err)
		}
	case "server":
		if err := cmdServer(cfg, local, *once); err != nil {
			fatal(err)
		}
	case "view":
		if err := cmdView(cfg, local, *once); err != nil {
			fatal(err)
		}
	default:
		ad := config.Default().Adapters[0]
		for _, l := range local {
			if l.Name == config.AdapterClaudeCodeLocal {
				ad = l
				break
			}
		}
		if err := run(cfg, ad, *once); err != nil {
			fatal(err)
		}
	}
}

// admitCommand applies what a command may do with its storage root, before
// anything else touches it: a command that writes refuses pulled copies,
// which keep the remote's session ids and sequence numbers, and a reader of
// a pulled snapshot is admitted and holds a lease until it ends. asz server
// listens before its first pass and goes on serving when a pass fails, and a
// receiver starts before any pass, so the root lock's own refusal would come
// too late for them. Identities given on the command line are held to the
// rule every name follows before any path is made from them.
func admitCommand(cmd string, cfg *config.Config) error {
	root, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	switch cmd {
	case "sources", "collect", "server", "parse", "push", "repack":
		return refuseCopyRoot(cmd, root)
	case "index", "verify":
		if err := checkIdentity("session", arg(0), true); err != nil {
			return err
		}
	case "show":
		if err := checkIdentity("session", arg(0), true); err != nil {
			return err
		}
	case "conversation":
		if err := checkIdentity("conversation", arg(0), false); err != nil {
			return err
		}
	case "view":
	default:
		return nil
	}
	_, err = admitRoot(cmd, cfg, root)
	return err
}

// startLangSmith opens a langsmith-ingest receiver and leaves it listening for
// the life of the process. What it accepts waits in the inbox; the pipeline's
// next pass converts it, which is why this only starts the listener.
func startLangSmith(cfg *config.Config, ad config.Adapter) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(zoneRoot, 0o755); err != nil {
		return err
	}
	// A receiver can start on an empty root, and a pull admits only an empty
	// directory. Checking for copies and making the inbox in one hold of the
	// root lock means exactly one of the two proceeds: a pull that comes after
	// finds the inbox, and one that came before left its marker.
	lock, err := storage.LockRootWait(zoneRoot, rootWait)
	if err != nil {
		return fmt.Errorf("%s: %w", ad.Name, err)
	}
	r := &langsmith.Receiver{Zone: storage.NewZone(zoneRoot), Listen: ad.Listen, Token: ad.Token}
	err = os.MkdirAll(langsmith.NewInbox(r.Zone).Dir(), 0o755)
	_ = lock.Unlock()
	if err != nil {
		return err
	}
	if err := r.Start(); err != nil {
		return err
	}
	guarded := "any key accepted"
	if ad.Token != "" {
		guarded = "a token is required"
	}
	fmt.Printf("receiver    : %s on %s; point LANGSMITH_ENDPOINT at it; %s\n",
		ad.Name, r.Addr(), guarded)
	return nil
}

// withoutReceivers drops the adapters that have no source to list. A receiver
// discovers nothing: what it will land is whatever is sent to it.
func withoutReceivers(ads []config.Adapter) []config.Adapter {
	var out []config.Adapter
	for _, ad := range ads {
		if ad.Name != config.AdapterLangSmithIngest {
			out = append(out, ad)
		}
	}
	return out
}

func cmdSources(cfg *config.Config, ad config.Adapter, once bool) error {
	if ad.Name == config.AdapterChanges || ad.Name == config.AdapterClaudeCodeChanges {
		return cmdSourcesChanges(cfg, ad, once)
	}
	if ad.Name == config.AdapterClaudeCodeProvider {
		return cmdSourcesProvider(cfg, ad, once)
	}
	if ad.Name == config.AdapterKiroLocal {
		return cmdSourcesKiro(cfg, ad, once)
	}
	if ad.Name == config.AdapterCodexLocal {
		return cmdSourcesCodex(cfg, ad, once)
	}
	if err := printSourceRetention(cfg, ad); err != nil {
		return err
	}
	root, err := claudecode.ResolveSourceRoot(ad.SourceRoot)
	if err != nil {
		return err
	}
	all, err := claudecode.Discover(root)
	if err != nil {
		return err
	}
	m := claudecode.NewMatcher(ad.Include, ad.Exclude)
	var sessions []claudecode.Session
	for _, s := range all {
		if m.Match(s) {
			sessions = append(sessions, s)
		}
	}
	fmt.Printf("source root: %s\n", root)
	if n := len(all) - len(sessions); n > 0 {
		fmt.Printf("filtered   : %d session(s) excluded by config\n", n)
	}
	fmt.Println()

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tDIRS\tSTREAMS\tMETA\tJOURNAL\tMANIFEST")
	var totalStreams int
	for _, s := range sessions {
		var streams, metas, journals, manifests int
		for _, src := range s.Sources {
			switch src.Kind {
			case claudecode.SrcMainTranscript, claudecode.SrcAgentTranscript:
				streams++
			case claudecode.SrcAgentMeta:
				metas++
			case claudecode.SrcJournal:
				journals++
			case claudecode.SrcWorkflowManifest:
				manifests++
			}
		}
		totalStreams += streams
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\n", s.ID, len(s.Dirs), streams, metas, journals, manifests)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\n%d sessions, %d streams\n", len(sessions), totalStreams)

	// A session spread over several source directories is normal - a child
	// agent running in a different working directory is filed under that
	// directory instead. Surfacing it makes the session-first grouping visible.
	var multi []string
	for _, s := range sessions {
		if len(s.Dirs) > 1 {
			multi = append(multi, fmt.Sprintf("  %s  (%d dirs)", s.ID, len(s.Dirs)))
		}
	}
	if len(multi) > 0 {
		sort.Strings(multi)
		fmt.Printf("\n%d session(s) span more than one source directory:\n", len(multi))
		for _, m := range multi {
			fmt.Println(m)
		}
	}
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ID)
	}
	return sayRetired(cfg, ids)
}

// sayRetired lists the sessions a source holds that are retired in the
// storage root. They are not collected again, whatever the source holds of
// them, and a person reading the source's list would not otherwise know.
func sayRetired(cfg *config.Config, ids []string) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	zone := storage.NewZone(zoneRoot)
	var retired []string
	for _, id := range ids {
		if ok, err := storage.Retired(zone, id); err != nil {
			return err
		} else if ok {
			retired = append(retired, id)
		}
	}
	if len(retired) == 0 {
		return nil
	}
	sort.Strings(retired)
	fmt.Printf("\n%d session(s) are retired in %s and are not collected again:\n", len(retired), zoneRoot)
	for _, id := range retired {
		fmt.Printf("  %s\n", id)
	}
	return nil
}

// cmdIndex reports what the derived index holds, which is the surface the
// assembler resolves structure against.
func cmdIndex(cfg *config.Config, _ config.Adapter, _ bool) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	z := storage.NewZone(zoneRoot)

	want := arg(0)

	sessions, err := sessionDirs(zoneRoot)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tENTRIES\tBLOCKS\tSTREAMS\tSTRINGS\tINDEXED_SEQ")
	var totE, totB int
	var detail *index.Index
	var detailID string
	for _, id := range sessions {
		if want != "" && id != want {
			continue
		}
		ix, ok, err := index.Load(z.IndexDir(id), id)
		if err != nil || !ok {
			continue
		}
		stt, _ := storage.LoadIndexState(z.IndexStatePath(id), id)
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\n", id, len(ix.Entries), len(ix.Blocks),
			len(ix.Streams()), ix.Strings.Len(), stt.IndexedSeq)
		totE += len(ix.Entries)
		totB += len(ix.Blocks)
		if want != "" {
			detail, detailID = ix, id
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\ntotal: %d entries, %d joinable blocks\n", totE, totB)

	if detail != nil {
		printIndexDetail(detail, detailID)
	}
	return nil
}

func printIndexDetail(ix *index.Index, id string) {
	ix.Build()
	names := map[index.Kind]string{
		index.KindUser: "user", index.KindAssistant: "assistant",
		index.KindAttachment: "attachment", index.KindSystem: "system",
		index.KindMeta: "agent_meta", index.KindJournal: "journal",
		index.KindManifest: "manifest", index.KindScript: "script",
		index.KindOther: "other", index.KindUnknown: "unknown", index.KindChanges: "changes",
		index.KindProviderBody: "provider_body", index.KindExecution: "execution",
	}
	byKind := map[index.Kind]int{}
	msgs := map[uint32]int{}
	var withCall, withRecord, withRun int
	for i := range ix.Entries {
		e := &ix.Entries[i]
		byKind[e.Kind]++
		if e.Record != 0 {
			withRecord++
		}
		if e.Call != 0 {
			withCall++
			msgs[e.Call]++
		}
		if e.Run != 0 {
			withRun++
		}
	}
	fmt.Printf("\n%s\n\nrecord kinds:\n", id)
	type kv struct {
		k index.Kind
		n int
	}
	var ks []kv
	for k, n := range byKind {
		ks = append(ks, kv{k, n})
	}
	sort.Slice(ks, func(a, b int) bool { return ks[a].n > ks[b].n })
	for _, x := range ks {
		fmt.Printf("  %-12s %8d\n", names[x.k], x.n)
	}

	var tu, tr int
	toolNames := map[uint32]int{}
	for i := range ix.Blocks {
		if b := &ix.Blocks[i]; b.Kind == index.BlockToolUse {
			tu++
			toolNames[b.Name]++
		} else if b.Kind == index.BlockToolResult {
			tr++
		}
	}
	fmt.Printf("\njoinable blocks:\n  tool_use     %8d\n  tool_result  %8d\n", tu, tr)
	if len(msgs) > 0 {
		fmt.Printf("\nprovider calls: %d distinct message ids over %d fragment records (mean %.2f)\n",
			len(msgs), withCall, float64(withCall)/float64(len(msgs)))
	}
	fmt.Printf("\nidentity coverage: uuid=%d  run=%d  of %d entries\n",
		withRecord, withRun, len(ix.Entries))

	type tn struct {
		n    int
		name string
	}
	var tns []tn
	for tid, n := range toolNames {
		tns = append(tns, tn{n, ix.Strings.String(tid)})
	}
	sort.Slice(tns, func(a, b int) bool { return tns[a].n > tns[b].n })
	fmt.Println("\ntop tools:")
	for i, t := range tns {
		if i >= 8 {
			break
		}
		fmt.Printf("  %-14s %7d\n", t.name, t.n)
	}

	// A sample of entries, showing that one index spans every stream and every
	// landed sequence in the session.
	fmt.Println("\nsample entries (one index, all streams, all rounds):")
	et := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(et, "  SEQ\tROW\tKIND\tSTREAM\tRECORD\tCALL")
	shown, perStream := 0, map[uint32]int{}
	for i := range ix.Entries {
		e := &ix.Entries[i]
		if perStream[e.Stream] >= 2 || shown >= 12 {
			continue
		}
		perStream[e.Stream]++
		shown++
		fmt.Fprintf(et, "  %d\t%d\t%s\t%s\t%s\t%s\n",
			e.Seq, e.Row, names[e.Kind],
			trunc(ix.Strings.String(e.Stream), 18),
			trunc(ix.Strings.String(e.Record), 13),
			trunc(ix.Strings.String(e.Call), 16))
	}
	_ = et.Flush()
}

func trunc(s string, n int) string {
	if s == "" {
		return "-"
	}
	if len(s) <= n {
		return s
	}
	// The cut falls between characters, so a line of box drawing or of
	// another script does not end in half a character.
	cut := n - 1
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// cmdShow resolves an identifier through the index to the landed record it
// names, and prints the payload.
//
// This is the same path materialisation takes, on one record: the index answers WHERE a
// record is - which landed file, which line - and only then are the bytes read.
// cmdVerify checks that landed data is contiguous and intact, using only the
// landed files - the source is usually gone by the time anyone asks.
func cmdVerify(cfg *config.Config, _ config.Adapter, _ bool) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	if admitted != nil {
		return verifySnapshot(admitted)
	}
	z := storage.NewZone(zoneRoot)

	want := arg(0)
	ids, err := sessionDirs(zoneRoot)
	if err != nil {
		return err
	}

	var sessions, streams, records, problems, relanded, tooLarge, unbuilt, removing int
	removed := map[string]int{}
	for _, id := range ids {
		if want != "" && id != want {
			continue
		}
		rep, err := verify.Session(z, id)
		if err != nil {
			return err
		}
		if len(rep.Streams) == 0 {
			continue
		}
		sessions++
		streams += len(rep.Streams)
		records += rep.Records
		problems += rep.Problems
		relanded += rep.Relanded
		tooLarge += rep.TooLarge
		unbuilt += rep.Unbuilt
		removing += rep.Removing
		for _, rf := range rep.Removed {
			removed[rf.Receiver]++
		}
		if !rep.OK() {
			fmt.Printf("%s: %d problem(s)\n", rep.Session, rep.Problems)
			for _, line := range rep.Details() {
				fmt.Printf("   %s\n", line)
			}
		}
	}

	fmt.Printf("checked %d session(s), %d stream(s), %d records\n", sessions, streams, records)
	if relanded > 0 {
		// Expected after an interrupted pass, not a fault: data is landed before
		// the cursor is committed, so a crash repeats rather than loses.
		fmt.Printf("%d record(s) landed more than once by an interrupted pass; assembly removes them\n", relanded)
	}
	if tooLarge > 0 {
		// Omitted on purpose, so a landed file fits its byte budget. The
		// part keeps its size and digest.
		fmt.Printf("%d part(s) were too large to land and hold their size and digest only", tooLarge)
		if unbuilt > 0 {
			fmt.Printf("; %d provider body(ies) cannot be rebuilt for it", unbuilt)
		}
		fmt.Println()
	}

	if n := removed[sessiondata.ReceiverAccepted] + removed[sessiondata.ReceiverRejected] + removed[sessiondata.ReceiverUnconfirmed]; n > 0 {
		// Removed on purpose, by retention. A skeleton keeps every
		// record's place and the file's digest, so the checks go on through
		// it, but the content is gone and is not verified here.
		fmt.Printf("%d file(s) were removed by retention and are not verified: the receiver accepted %d, accepted %d with rejected records, and confirmed nothing of %d\n",
			n, removed[sessiondata.ReceiverAccepted], removed[sessiondata.ReceiverRejected], n-removed[sessiondata.ReceiverAccepted]-removed[sessiondata.ReceiverRejected])
	}

	if removing > 0 {
		// A removal stopped part way, as by a crash. It deletes these
		// bodies too, and the next pass finishes it.
		fmt.Printf("%d provider body(ies) of a removal in progress no longer rebuild: the removal deleted a body they are built from first, and the next pass deletes them too\n", removing)
	}

	// A retired session keeps nothing to verify, only its marker. What is
	// left of one whose retirement has not finished is checked above, as
	// any session is.
	if retired, err := storage.RetiredSessions(storage.NewZone(zoneRoot)); err != nil {
		return err
	} else if len(retired) > 0 {
		fmt.Printf("%d session(s) are retired, and none is collected again\n", len(retired))
	}

	// A conversation's rounds are checked too. They are a digest chain, so a
	// missing or edited round is detectable in a way landed files are not, and
	// the check costs one pass over a directory that is far smaller than the data.
	chains, rounds, chainProblems, err := verifyChains(zoneRoot, want)
	if err != nil {
		return err
	}
	if chains > 0 {
		fmt.Printf("checked %d conversation chain(s), %d round(s)\n", chains, rounds)
	}

	problems += chainProblems
	if problems > 0 {
		return fmt.Errorf("%d contiguity or integrity problem(s)", problems)
	}
	fmt.Println("all landed data is contiguous and matches its digests")
	return nil
}

// verifyChains walks every conversation chain in the zone, and binds each
// round to the landed files it consumed. A file a round names that is gone
// is reported here, by round and sequence. The stream checks may show the
// same loss as a gap, but only the chain names the file.
func verifyChains(root, want string) (chains, rounds, problems int, err error) {
	base := filepath.Join(root, "_conversations")
	items, rerr := os.ReadDir(base)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return 0, 0, 0, nil
		}
		return 0, 0, 0, rerr
	}
	z := storage.NewZone(root)
	for _, d := range items {
		if !d.IsDir() || (want != "" && d.Name() != want) {
			continue
		}
		rep, verr := verify.Chain(z, d.Name(), nil)
		if verr != nil {
			return chains, rounds, problems, verr
		}
		chains++
		rounds += len(rep.Rounds)
		problems += rep.Problems
		if !rep.OK() {
			fmt.Printf("%s: %d problem(s) in the chain\n", rep.Conversation, rep.Problems)
			for _, line := range rep.Details() {
				fmt.Printf("   %s\n", line)
			}
		}
	}
	return chains, rounds, problems, nil
}

func cmdShow(cfg *config.Config, _ config.Adapter, _ bool) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	z := storage.NewZone(zoneRoot)

	session, want := arg(0), arg(1)
	if session == "" || want == "" {
		return fmt.Errorf("usage: asz show SESSION ID   (a record uuid or a tool_use id)")
	}

	ix, ok, err := index.Load(z.IndexDir(session), session)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no index for session %s", session)
	}

	// A tool-use id resolves to every block carrying it - normally the call and
	// its result, which is the join in its most direct form.
	if blocks := ix.ToolBlocks(want); len(blocks) > 0 {
		fmt.Printf("tool-use id %s resolves to %d block(s)\n\n", want, len(blocks))
		for _, b := range blocks {
			e := &ix.Entries[b.Entry]
			kind := "tool_use"
			if b.Kind == index.BlockToolResult {
				kind = "tool_result"
			}
			fmt.Printf("── %s  block %d of record  stream=%s\n", kind, b.Ord, ix.Strings.String(e.Stream))
			if err := printEntry(z, session, e); err != nil {
				return err
			}
		}
		return nil
	}

	e, found := ix.EntryByRecord(want)
	if !found {
		return fmt.Errorf("id %q not found in the index for %s", want, session)
	}
	return printEntry(z, session, e)
}

// receiverSays puts what a receiver confirmed of a removed file in words.
func receiverSays(receiver string) string {
	switch receiver {
	case sessiondata.ReceiverAccepted:
		return "the receiver accepted the file"
	case sessiondata.ReceiverRejected:
		return "the receiver accepted the file and rejected some of its records"
	}
	return "no receiver confirmed the file"
}

// printEntry locates one indexed record on disk and prints it.
func printEntry(z *storage.Zone, session string, e *index.Entry) error {
	// seq selects the landed file; row selects the line within it.
	path, err := landedPathForSeq(z, session, e.Seq)
	if err != nil {
		return err
	}
	fmt.Printf("   index : seq=%d row=%d\n", e.Seq, e.Row)
	fmt.Printf("   file  : %s\n", strings.TrimPrefix(path, z.Root()+"/"))

	f, err := storage.OpenLanded(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := sessiondata.NewReader(f)
	if err != nil {
		return err
	}
	if rm := r.Header().Removed; rm != nil {
		fmt.Printf("   removed: %s by retention. Its content is gone from this root; %s\n", rm.At, receiverSays(rm.Receiver))
	}
	for row := uint32(1); ; row++ {
		rec, rerr := r.Next()
		if rerr != nil {
			return fmt.Errorf("row %d not found in %s", e.Row, path)
		}
		if row != e.Row {
			continue
		}
		fmt.Printf("   source: ord=%d off=%d sha=%s bytes=%d   (where it came from)\n",
			rec.Ord, rec.Off, rec.Sha, rec.Bytes)
		fmt.Printf("   from  : %s", rec.From)
		if rec.Trigger != "" {
			fmt.Printf("   trigger: %s", rec.Trigger)
		}
		if len(rec.Flags) > 0 {
			fmt.Printf("   flags: %s", strings.Join(rec.Flags, ","))
		}
		fmt.Println()
		for i, p := range rec.Parts {
			fmt.Printf("   part %d  %-9s", i, p.Kind)
			switch {
			case p.Name != "":
				fmt.Printf("%s", p.Name)
			case p.Of != "":
				fmt.Printf("of %s", trunc(p.Of, 24))
			}
			fmt.Printf("   %s, %d bytes\n", p.State, p.Bytes)
			if p.Text != "" {
				fmt.Printf("      %s\n", trunc(strings.ReplaceAll(p.Text, "\n", " "), 300))
			}
			if len(p.Data) > 0 {
				fmt.Printf("      %s\n", trunc(string(p.Data), 300))
			}
		}
		for _, d := range rec.Dropped {
			fmt.Printf("   dropped %s, %d bytes  (%s)\n", d.What, d.Bytes, sessiondata.WhyText(d.Why))
		}
		fmt.Println()
		return nil
	}
}

// landedPathForSeq finds the landed file carrying a sequence.
func landedPathForSeq(z *storage.Zone, session string, seq uint32) (string, error) {
	// The sequence is unique across the session. An indexed Run groups
	// model calls; it is not the workflow directory that holds a file.
	files, err := storage.LandedFiles(z, session)
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if file.Seq == uint64(seq) {
			return file.Path, nil
		}
	}
	return "", fmt.Errorf("no landed file with seq %d in %s", seq, z.SessionDir(session))
}

// cmdCollect is the pipeline, on the collector's interval: land what is new
// from every local source, parse what moved, and send what the export block
// asks for. It is one pass with -once or collector.mode: once, and runs
// until it is stopped otherwise.
//
// It takes every enabled local adapter at once, rather than one at a time,
// so a source that watches does not keep the others from ever running.
func cmdCollect(cfg *config.Config, ads []config.Adapter, once bool) error {
	zoneRoot, err := cfg.ResolvedRoot()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(zoneRoot, 0o755); err != nil {
		return err
	}
	zone := storage.NewZone(zoneRoot)
	ref, err := newRefresher(nil, zone, ads, pipelineMetrics(cfg), cfg.Parse.MaxRoundBytes, once)
	if err != nil {
		return err
	}
	if ref == nil {
		return fmt.Errorf("collect: no local source found under the configured adapters")
	}
	pusher, closeClient, err := newPusher(cfg, zoneRoot)
	if err != nil {
		return err
	}
	defer closeClient()
	ref.pusher = pusher
	metadataOnly, retire, err := cfg.Storage.Retention.Durations()
	if err != nil {
		return err
	}
	ref.retain(metadataOnly, retire)
	if once || ref.base.Mode == config.ModeOnce {
		// Nothing follows a single pass, so whatever it could not do is
		// reported rather than left for a pass that never comes.
		ref.last = true
		if pusher != nil {
			pusher.WaitForExport = exportWait
		}
	}

	fmt.Printf("storage root: %s\n", zoneRoot)
	printPipeline(ref, cfg)
	err = ref.pass()
	if once || ref.base.Mode == config.ModeOnce {
		// A single pass that left work behind must not look like a clean
		// one: an unattended backfill is read by its exit status.
		return err
	}
	ref.loop()
	return nil
}

// pipelineMetrics is the metrics a pipeline derives: the configured ones when
// they will be sent, and none otherwise. With no endpoint, or with
// export.otlp.metrics off, every request a pass derived stayed in the spool,
// which only grew. A root that never derived starts, once an endpoint is set,
// with a first derivation bounded by the look-back; asz push derives too.
func pipelineMetrics(cfg *config.Config) config.Metrics {
	m := cfg.Metrics
	if !cfg.MetricsSent() {
		off := false
		m.Enabled = &off
	}
	return m
}

// newDeriver is the metrics derivation over a root. A single pass is the
// backfill path over history that already exists, with no later pass to
// derive what it left waiting, so it never waits for the next file of a
// stream; only a watching collector does.
func newDeriver(zone *storage.Zone, mc config.Metrics, once bool) (*metrics.Deriver, error) {
	lookback, err := mc.LookbackDuration()
	if err != nil {
		return nil, err
	}
	opts := metrics.Options{Lookback: lookback, Version: version}
	if once {
		opts.Grace = -1
	}
	return &metrics.Deriver{Zone: zone, Options: opts}, nil
}

func lookbackWord(d time.Duration) string {
	if d == 0 {
		return "none"
	}
	return d.String()
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "%s: %v\n", filepath.Base(os.Args[0]), err)
	releaseAdmission()
	os.Exit(1)
}
