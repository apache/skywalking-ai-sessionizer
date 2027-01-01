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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/claudecode"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/claudecodechanges"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/claudecodeprovider"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/kiro"
	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/langsmith"
	"github.com/apache/skywalking-ai-sessionizer/internal/config"
	"github.com/apache/skywalking-ai-sessionizer/internal/export/otlp"
	"github.com/apache/skywalking-ai-sessionizer/internal/judge"
	"github.com/apache/skywalking-ai-sessionizer/internal/metrics"
	"github.com/apache/skywalking-ai-sessionizer/internal/retention"
	"github.com/apache/skywalking-ai-sessionizer/internal/scenario/remove"
	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
	"github.com/apache/skywalking-ai-sessionizer/internal/view"
	"github.com/apache/skywalking-ai-sessionizer/pkg/sessionflow"
)

// changesSource is one recorder directory the changes adapter reads: its
// collector, the session filter of that adapter entry, and the directory.
type changesSource struct {
	col   *claudecodechanges.Collector
	match func(claudecodechanges.Session) bool
	src   string
}

// changesFor is the changes source that reads root, or the first source
// when none does, so a scenario remover that expects the build's own
// directory can say which one is read instead. Empty when there is none.
func (r *refresher) changesFor(root string) changesSource {
	for _, cs := range r.changes {
		if sameDir(cs.src, root) {
			return cs
		}
	}
	if len(r.changes) > 0 {
		return r.changes[0]
	}
	return changesSource{}
}

// sameDir reports whether two paths name one directory: the same after
// cleaning, or after following symbolic links where the paths exist.
func sameDir(a, b string) bool {
	canon := func(p string) string {
		p = filepath.Clean(p)
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return resolved
		}
		return p
	}
	return canon(a) == canon(b)
}

// refresher is the pipeline: land what is new, parse what moved, and send
// what is now on disk.
//
// It is what asz collect runs on every period, and what asz server runs
// beside the page in one process. Two local sources feed it: Claude Code's
// own files, and the change records the asz plugin writes beside them.
// Either may be absent on a machine, and the other still refreshes.
//
// The page is optional. With one, every pass records what it did so the
// list page can show when the data was last refreshed and when it will be
// next; with none, asz collect prints the same numbers and nothing else
// changes. The page itself never writes.
type refresher struct {
	// adapters are the sources the pipeline was built for, which the
	// retention warning compares retire_after with.
	adapters []config.Adapter
	// retentionWarnings are said at startup, once in the pass log, and on
	// every status the page shows, so a person who sees only one of them
	// still learns that a resumed session may not be collected.
	retentionWarnings     []string
	saidRetentionWarnings bool
	// saidRetired names the retired sessions this process has said it found
	// evidence of, so each is said once.
	saidRetired map[string]bool
	// srv is the page to keep current, or nil when nothing is served.
	srv     *view.Server
	pusher  *otlp.Pusher
	zone    *storage.Zone
	deriver *metrics.Deriver
	col     *claudecode.Collector
	match   func(claudecode.Session) bool
	// changes holds one recorder directory per changes adapter entry. A
	// machine can run Claude Code's plugin and a LangChain shim at once,
	// each writing its own directory, and one collector reads them all.
	changes []changesSource
	// provider lands the bodies Claude Code wrote for its model provider,
	// and providerAd holds its filter settings.
	provider   *claudecodeprovider.Collector
	providerAd config.Adapter
	// kiroCol lands the sessions Kiro's V3 engine writes, and kiroMatch is
	// its session filter.
	kiroCol   *kiro.Collector
	kiroMatch func(kiro.Session) bool
	// kiroSkipped is what the last pass said Kiro wrote and is not read, so
	// a pass says it again only when it changed.
	kiroSkipped string
	// codexCol lands the threads Codex writes, and codexMatch is its
	// session filter. codexSkipped is to it what kiroSkipped is to Kiro.
	codexCol     *codex.Collector
	codexMatch   func(codex.Session) bool
	codexSkipped string
	// The directories the collectors read. They are checked on every pass,
	// not once, so a source that appears later is picked up.
	colSource      string
	providerSource string
	kiroSource     string
	codexSource    string
	interval       time.Duration
	maxRound       int64
	// pushAfter is when sending may resume, set when a receiver asks to be
	// left alone for longer than one period. Zero means now.
	pushAfter time.Time
	// waiting and unreadable are the provider body counts the last pass
	// printed, so a pass that changes either says so.
	waiting, unreadable int

	// base carries the status fields that do not change between passes.
	base view.Status

	// full asks the next pass to parse every session rather than only the
	// ones that landed data. The first pass must: rounds can be behind the
	// landed data when an earlier collect was never followed by a parse.
	full bool

	// last says no pass follows this one, which a single pass has. Work
	// another process was holding is then not deferred but lost, because
	// nothing comes back for it, so this pass has to report it instead of
	// passing it on.
	last bool

	// retry holds sessions another builder was writing when this pass
	// reached them. They are not failures, but their landed data is not
	// parsed yet and nothing else will bring them back: a later pass looks
	// only at what moved, and a session whose source has stopped growing
	// never moves again. So they are carried until one pass gets the lock.
	retry map[string]bool

	// unparsed holds sessions whose parse failed. They are parsed again on
	// every pass until one succeeds, for the same reason as retry, and no
	// removal takes them meanwhile: a chain whose watermark reaches the last
	// landed file can still have revisions left to write, so the watermark
	// alone does not say the chain is complete.
	unparsed map[string]bool

	// langsmith converts what the langsmith-ingest receiver accepted. It is
	// not a collector of sources: there is nothing to poll, only an inbox to
	// drain.
	langsmith *langsmith.Collector

	// remover removes the sessions a scenario build marked, once all of
	// each is sent. It exists when claude-code-local is enabled, and it runs
	// only while this pipeline holds the scenario lock. A root no build wrote
	// has no marker, so nothing there is ever removed.
	remover *remove.Remover
	// retention keeps only the metadata of conversations idle longer than
	// storage.retention.metadata_only_after, and finishes a removal an
	// earlier pass left in progress. It never runs over a scenario root, which has its own.
	retention *retention.Remover
	// scenarioLock is held for the life of the process once the root is a
	// scenario root. scenarioWait is how long a single pass waits for it.
	scenarioLock *storage.SessionLock
	scenarioWait time.Duration
	// waitingSaid says a pass already reported that another pipeline holds
	// the scenario root, so later passes wait quietly; rootWaitingSaid says
	// the same of the root lock.
	waitingSaid, rootWaitingSaid bool
	// derive holds sessions the removal found not derived yet. The next
	// derivation takes them beside what moved, because a session that no
	// longer lands anything would otherwise never be derived again.
	derive map[string]bool
	// deferred holds real and scenario sessions whose metrics need another
	// pass. It is independent of removal: a completed real session can
	// still be waiting for its last file's grace while another stays busy.
	deferred map[string]bool

	// facts are what the passes established of each session, for the judge
	// policy: the last collection outcome, from the last pass that read the
	// session, and the parse identity. family names the adapter whose
	// sources a session's outcome came from.
	factsMu sync.Mutex
	facts   map[string]judge.Facts
	family  map[string]string
	// perSource keeps, per session, the last outcome each source gave.
	perSource map[string]map[string]storage.Outcome
	// policy judges after each watching pass, when judge.server is on.
	policy *judge.Policy
	// ctx ends when the server stops: no pass starts after it, and the
	// policy's run is stopped.
	ctx  context.Context
	stop context.CancelFunc
}

// The families of sources a session's outcome comes from.
const (
	familyClaudeCode = "claude-code"
	familyKiro       = "kiro"
	familyCodex      = "codex"
)

// sourceOutcomes are what one source of sessions established this pass.
type sourceOutcomes struct {
	// name tells the source apart, family the kind of session it feeds,
	// and primary says it is the source of the session's transcripts.
	name, family string
	primary      bool
	o            *storage.Outcomes
}

// noteOutcomes keeps what this pass established of each session. Each source
// keeps the last outcome it gave of a session, so one that is not read this
// pass, as transcripts Claude Code pruned, still counts with what it gave
// last, and a source that recovers counts as recovered. A session's outcome
// joins its sources'. A failure that names no session makes every session of
// its family unknown for this pass, and only this one. A session no source
// of its transcripts ever read is unknown.
func (r *refresher) noteOutcomes(sources []sourceOutcomes) {
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	if r.facts == nil {
		r.facts, r.family = map[string]judge.Facts{}, map[string]string{}
	}
	if r.perSource == nil {
		r.perSource = map[string]map[string]storage.Outcome{}
	}
	unattributed := map[string]bool{}
	primary := map[string]string{}
	for _, s := range sources {
		if s.primary {
			primary[s.family] = s.name
		}
		if s.o == nil {
			continue
		}
		if s.o.Unattributed {
			unattributed[s.family] = true
		}
		for id := range s.o.Seen {
			o := storage.OutcomeComplete
			if s.o.Left[id] {
				o = storage.OutcomeIncomplete
			}
			if r.perSource[id] == nil {
				r.perSource[id] = map[string]storage.Outcome{}
			}
			r.perSource[id][s.name] = o
			if s.primary || r.family[id] == "" {
				r.family[id] = s.family
			}
		}
	}
	for id, bySource := range r.perSource {
		family := r.family[id]
		o := storage.OutcomeUnknown
		if _, read := bySource[primary[family]]; read && !unattributed[family] {
			outs := make([]storage.Outcome, 0, len(bySource))
			for _, so := range bySource {
				outs = append(outs, so)
			}
			o = storage.Combine(outs...)
		}
		f := r.facts[id]
		f.Outcome = o
		r.facts[id] = f
	}
}

// noteParse keeps a session's parse identity: the head its chain reached
// and the highest landed sequence then, or nothing when the parse did not
// reach the end.
func (r *refresher) noteParse(id string, complete bool) {
	f := judge.Facts{}
	if complete {
		files, err := sessionflow.OpenChain(r.zone.Root(), id).List()
		_, landed, cerr := storage.Collected(r.zone, id)
		if err == nil && cerr == nil && len(files) > 0 {
			last := files[len(files)-1]
			f.Round, f.Digest, f.Landed = last.Round, last.Digest, landed
		}
	}
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	if r.facts == nil {
		r.facts, r.family = map[string]judge.Facts{}, map[string]string{}
	}
	f.Outcome = r.facts[id].Outcome
	r.facts[id] = f
}

// judgeFacts is a copy of the facts, for the policy.
func (r *refresher) judgeFacts() map[string]judge.Facts {
	r.factsMu.Lock()
	defer r.factsMu.Unlock()
	out := make(map[string]judge.Facts, len(r.facts))
	for id, f := range r.facts {
		out[id] = f
	}
	return out
}

// newRefresher wires the local adapters into one pipeline, or returns nil
// when no local adapter is enabled at all.
//
// A source directory that does not exist yet is kept, not dropped. The
// plugin may be installed after the pipeline starts, and a source that
// appears later has to be picked up without a restart; every pass looks
// again.
func newRefresher(srv *view.Server, zone *storage.Zone, ads []config.Adapter, mc config.Metrics, maxRound int64, once bool) (*refresher, error) {
	r := &refresher{srv: srv, zone: zone, adapters: ads, maxRound: maxRound, full: true, retry: map[string]bool{}, unparsed: map[string]bool{}}

	// One pipeline serves every adapter, so it needs one mode and one
	// period, and both have to be settled before anything is built: the
	// metrics derivation reads the mode, and a single pass derives history
	// differently from a watching one.
	mode := config.ModeOnce
	for _, ad := range ads {
		if ad.Collector.Mode == config.ModeWatch {
			mode = config.ModeWatch
		}
		if ad.Collector.Interval > 0 && (r.interval == 0 || ad.Collector.Interval < r.interval) {
			r.interval = ad.Collector.Interval
		}
	}
	if once {
		mode = config.ModeOnce
	}

	var names, sources []string
	for _, ad := range ads {
		switch ad.Name {
		case config.AdapterClaudeCodeLocal:
			src, err := claudecode.ResolveSourceRoot(ad.SourceRoot)
			if err != nil {
				return nil, err
			}
			r.col = claudecode.New(src, zone, ad.Collector.MaxDeltaBytes)
			r.match = claudecode.NewMatcher(ad.Include, ad.Exclude).Match
			r.colSource = src
			names, sources = append(names, ad.Name), append(sources, src)
		case config.AdapterLangSmithIngest:
			// The receiver lands nothing itself: it keeps what arrived, and
			// this converts it on the pipeline's own period.
			r.langsmith = &langsmith.Collector{Zone: zone,
				Ownership:      langsmith.Ownership{Keys: ad.ThreadKeys, Scope: ad.Scope},
				MaxDeltaBytes:  ad.Collector.MaxDeltaBytes,
				ProviderBodies: ad.ProviderBodies}
			names = append(names, ad.Name)
			sources = append(sources, "received on "+ad.Listen)
		case config.AdapterChanges, config.AdapterClaudeCodeChanges:
			src, err := claudecodechanges.ResolveSourceRoot(ad.SourceRoot)
			if err != nil {
				return nil, err
			}
			// The configuration compared the spellings; this compares the
			// directories, which is where the default gets its name, and
			// through any symbolic link, since /tmp and /private/tmp are
			// one directory on macOS.
			for _, cs := range r.changes {
				if sameDir(cs.src, src) {
					return nil, fmt.Errorf("config: two %s adapters read %s; name each directory once", config.AdapterChanges, src)
				}
			}
			r.changes = append(r.changes, changesSource{
				col: claudecodechanges.New(src, zone, ad.Collector.MaxDeltaBytes), match: changesMatch(ad), src: src})
			names, sources = append(names, ad.Name), append(sources, src)
		case config.AdapterClaudeCodeProvider:
			src, err := claudecodeprovider.ResolveSourceRoot(ad.SourceRoot)
			if err != nil {
				return nil, err
			}
			r.provider = claudecodeprovider.New(src, zone, ad.Collector.MaxDeltaBytes)
			r.providerAd = ad
			r.providerSource = src
			names, sources = append(names, ad.Name), append(sources, src)
		case config.AdapterKiroLocal:
			src, err := kiro.ResolveSourceRoot(ad.SourceRoot)
			if err != nil {
				return nil, err
			}
			r.kiroCol = kiro.New(src, zone, ad.Collector.MaxDeltaBytes)
			r.kiroMatch = kiro.NewMatcher(ad.Include, ad.Exclude).Match
			r.kiroSource = src
			names, sources = append(names, ad.Name), append(sources, src)
		case config.AdapterCodexLocal:
			src, err := codex.ResolveSourceRoot(ad.SourceRoot)
			if err != nil {
				return nil, err
			}
			r.codexCol = codex.New(src, zone, ad.Collector.MaxDeltaBytes)
			r.codexMatch = codex.NewMatcher(ad.Include, ad.Exclude).Match
			r.codexSource = src
			names, sources = append(names, ad.Name), append(sources, src)
		}
	}
	if r.col == nil && len(r.changes) == 0 && r.provider == nil && r.langsmith == nil && r.kiroCol == nil && r.codexCol == nil {
		// Nothing local is enabled and nothing feeds the pipeline, so there
		// is nothing to refresh, and the caller refuses to run. A root filled
		// somewhere else, such as one copied from another machine, is served
		// as it is by asz view.
		fmt.Fprintln(os.Stderr, "source   : no local adapter enabled; nothing is collected")
		return nil, nil
	}
	// Metrics are the root's, not an adapter's: one derivation reads every
	// landed file, whichever adapter landed it.
	if mc.On() {
		deriver, err := newDeriver(zone, mc, mode == config.ModeOnce)
		if err != nil {
			return nil, err
		}
		r.deriver = deriver
	}
	r.base = view.Status{Mode: mode, Adapter: strings.Join(names, "+"), Source: strings.Join(sources, ", ")}
	if mode == config.ModeWatch {
		r.base.IntervalMS = r.interval.Milliseconds()
	}
	// A build writes a session under claude-code-local's source, so only a
	// pipeline that collects from there can remove one.
	if r.col != nil {
		// A build writes its plugin output under the local source, so the
		// remover is given the changes source that reads there.
		cs := r.changesFor(filepath.Join(r.colSource, "plugins", "data"))
		r.remover = &remove.Remover{
			Zone: zone, Source: r.colSource, Local: r.col, LocalMatch: r.match,
			Changes: cs.col, ChangesRoot: cs.src, ChangesMatch: cs.match,
			Provider: r.provider, ProviderRoot: r.providerSource,
			Derives: r.deriver != nil,
		}
	}
	r.scenarioWait = exportWait
	return r, nil
}

// holdScenario takes the scenario lock when the root is a scenario root, and
// reports whether this pass may go on. A root is one when a claude-code
// build created _scenario in it. The check runs on every pass, so a feed
// started after the pipeline is covered from its first session.
//
// A second pipeline over the same root does nothing at all, rather than run
// without removing. Its collector could make an emptied session directory
// again and save cursors there, and its parser could publish over evidence
// that is gone.
func (r *refresher) holdScenario() (bool, error) {
	if r.scenarioLock != nil {
		return true, nil
	}
	root := r.zone.Root()
	fi, err := os.Stat(filepath.Join(root, storage.ScenarioDir))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, err
	case !fi.IsDir():
		return true, nil
	}
	lockPath := filepath.Join(root, storage.ScenarioDir, ".lock")
	var lock *storage.SessionLock
	if r.last {
		// A single pass has to do its work or say it could not.
		lock, err = storage.LockScenarioWait(root, r.scenarioWait)
		if errors.Is(err, storage.ErrScenarioBusy) {
			err = fmt.Errorf("another pipeline holds this scenario root (%s) and did not release it within %s; nothing was done", lockPath, r.scenarioWait)
			st := r.base
			st.LastError = err.Error()
			r.setStatus(st)
			return false, err
		}
	} else {
		lock, err = storage.LockScenario(root)
		if errors.Is(err, storage.ErrScenarioBusy) {
			if !r.waitingSaid {
				msg := fmt.Sprintf("another pipeline holds %s; this one does nothing until it is released", lockPath)
				fmt.Printf("waiting  : %s\n", msg)
				st := r.base
				if r.srv != nil {
					st.LastRefresh = r.srv.Status().LastRefresh
				}
				st.LastError = msg
				r.setStatus(st)
				r.waitingSaid = true
			}
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	r.scenarioLock, r.waitingSaid = lock, false
	fmt.Printf("scenario : this pipeline holds %s; %s\n", lockPath, r.removalSays())
	return true, nil
}

// close releases the scenario lock. The commands never call it, because the
// lock lives as long as the process, and the system releases it when the
// process ends. Tests call it, to put a second pipeline on the same root.
func (r *refresher) close() {
	if r.scenarioLock != nil {
		_ = r.scenarioLock.Unlock()
		r.scenarioLock = nil
	}
}

// removeInput is what a removal needs to know about this pipeline that the
// root does not say: where it sends, what it sends, and what it is holding
// back to parse again.
func (r *refresher) removeInput() remove.Input {
	busy := map[string]bool{}
	for id := range r.retry {
		busy[id] = true
	}
	for id := range r.unparsed {
		busy[id] = true
	}
	in := remove.Input{Busy: busy}
	if r.pusher != nil {
		in.Endpoint, in.SendLogs, in.SendMetrics = r.pusher.Endpoint, !r.pusher.NoLogs, !r.pusher.NoMetrics
		in.SendJudgments = r.pusher.Judgments
	}
	return in
}

// removalSays is what a scenario : line says about removal. It asks the
// check each removal pass makes before it looks at any session. Before, the
// line promised a removal whenever there was an endpoint, even with metrics
// sending off or the changes adapter reading another directory, where every
// session is kept.
func (r *refresher) removalSays() string {
	if r.remover == nil {
		return "no session is removed: claude-code-local is not enabled, and a build writes every session under its source directory"
	}
	if reason := r.remover.Blocked(r.removeInput()); reason != "" {
		return "no session is removed: " + reason
	}
	return "a session a build marked is removed by its policy once all of it is sent"
}

// present reports whether a source directory is there to be read.
//
// optional says what a missing directory means. For the plugin's records it
// is ordinary: the plugin may not be installed, or may not have run yet, and
// the next pass looks again. For the runtime's own transcripts it is a
// misconfiguration worth stopping on, which is what the collector has always
// said about a source root it cannot read.
//
// Anything other than "it is not there", a permission that was taken away or
// a disk that stopped answering, is always returned. A pass that collected
// nothing for that reason must not look like a pass that had nothing to
// collect.
func present(dir string, optional bool) (bool, error) {
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) && optional {
			return false, nil
		}
		return false, fmt.Errorf("source %s: %w", dir, err)
	}
	return true, nil
}

// retain sets the retention: how long a conversation may be idle before only
// its metadata is kept, and before it is retired. Zero does nothing at that
// level, though a removal or a retirement an earlier pass left in progress is
// still finished.
func (r *refresher) retain(metadataOnly, retire time.Duration) {
	r.retention = &retention.Remover{Zone: r.zone, MetadataOnlyAfter: metadataOnly, RetireAfter: retire, Metrics: r.deriver != nil}
	r.retentionWarnings = retentionWarnings(r.adapters, retire)
	r.setStatus(r.base)
}

// forget drops what the page cached of sessions whose files were removed,
// so it reads their skeletons from then on, or that were retired: the list
// no longer names a retired conversation, so nothing would read it again to
// drop it.
func (r *refresher) forget(sessions []string) {
	if r.srv == nil {
		return
	}
	for _, id := range sessions {
		r.srv.Forget(id)
	}
}

// holdRoot takes the root lock for one pass, or returns nil when this pass
// does nothing. Every command that writes to the root holds it for a pass,
// so two commands never write the same root at once. A single pass waits for
// it, since it was asked to do its work; a watching pass that finds it held
// does nothing this period, and says so once.
func (r *refresher) holdRoot() (*storage.SessionLock, error) {
	root := r.zone.Root()
	lockPath := filepath.Join(root, storage.RootLockDir, ".lock")
	if r.last {
		lock, err := storage.LockRootWait(root, r.scenarioWait)
		if errors.Is(err, storage.ErrRootBusy) {
			err = fmt.Errorf("another command holds this storage root (%s) and did not release it within %s; nothing was done", lockPath, r.scenarioWait)
			st := r.base
			st.LastError = err.Error()
			r.setStatus(st)
		}
		return lock, err
	}
	lock, err := r.lockForPass(root)
	if errors.Is(err, storage.ErrRootBusy) {
		if !r.rootWaitingSaid {
			msg := fmt.Sprintf("another command holds %s; this pass does nothing until it is released", lockPath)
			fmt.Printf("waiting  : %s\n", msg)
			st := r.base
			if r.srv != nil {
				st.LastRefresh = r.srv.Status().LastRefresh
			}
			st.LastError = msg
			r.setStatus(st)
			r.rootWaitingSaid = true
		}
		return nil, nil
	}
	r.rootWaitingSaid = false
	return lock, err
}

// pass lands what is new from every source, writes a round wherever
// something moved, sends what the receiver is owed, and records the result
// for the page.
//
// It returns what went wrong, so a single pass can exit non-zero rather
// than leave a backfill half done without saying so. A watching pass logs
// the same and goes round again.
func (r *refresher) pass() error {
	if !r.saidRetentionWarnings {
		for _, line := range r.retentionWarnings {
			fmt.Fprintf(os.Stderr, "  warning: %s\n", line)
		}
		r.saidRetentionWarnings = true
	}
	// A pass that cannot hold a scenario root lands, parses and sends nothing.
	if held, err := r.holdScenario(); !held {
		return err
	}
	rootLock, err := r.holdRoot()
	if rootLock == nil {
		return err
	}
	defer func() { _ = rootLock.Unlock() }()
	start := time.Now()
	first := r.full

	st := r.base
	if r.srv != nil {
		st.LastRefresh = r.srv.Status().LastRefresh
	}
	st.Refreshing = true
	r.setStatus(st)

	var errs []error
	var landed, records, sessionsSeen, pending, conflicts, busy int
	var waiting, unreadable int
	// dropped counts the LangSmith runs not collected this pass because their
	// conversation could not be told.
	var dropped int
	// retired names the retired sessions a collector found evidence of, and
	// retiredNow counts the sessions retired this pass, by a retirement that
	// began in it or one it finished.
	var retired []string
	retiredNow := 0
	changed := map[string]bool{}

	// A removal an earlier pass left in progress is finished first, before
	// anything lands into its session.
	if r.retention != nil && r.scenarioLock == nil {
		res := r.retention.Recover()
		errs = append(errs, res.Errors...)
		r.forget(res.Removed)
		r.forget(res.Retired)
		retiredNow = len(res.Retired)
	}

	var cs *claudecode.Stats
	// collected says a collector reached its source this pass. The first
	// derivation over a root is bounded by the look-back and runs once, so
	// it waits for a source to be there.
	collected := false
	colHere := false
	var sources []sourceOutcomes
	note := func(name, family string, primary bool, o *storage.Outcomes) {
		sources = append(sources, sourceOutcomes{name: name, family: family, primary: primary, o: o})
	}
	if r.col != nil {
		var cerr error
		if colHere, cerr = present(r.colSource, false); cerr != nil {
			errs = append(errs, cerr)
			note(config.AdapterClaudeCodeLocal, familyClaudeCode, true, &storage.Outcomes{Unattributed: true})
		}
	}
	if colHere {
		collected = true
		var err error
		cs, err = r.col.CollectAll(r.match)
		if err != nil {
			errs = append(errs, err)
			cs = &claudecode.Stats{Outcomes: storage.Outcomes{Unattributed: true}}
		}
		note(config.AdapterClaudeCodeLocal, familyClaudeCode, true, &cs.Outcomes)
		errs = append(errs, cs.Errors...)
		landed, records, sessionsSeen = cs.SourcesLanded, cs.Records, cs.Sessions
		pending += cs.Pending
		conflicts += cs.Conflicts
		busy += cs.Busy
		for _, id := range cs.Changed {
			changed[id] = true
		}
		retired = append(retired, cs.Retired...)
	}
	// Each recorder directory is collected on its own: one that is absent,
	// or fails, leaves the others collected.
	for _, cs := range r.changes {
		changesHere, cherr := present(cs.src, true)
		if cherr != nil {
			errs = append(errs, cherr)
			note(config.AdapterChanges+":"+cs.src, familyClaudeCode, false, &storage.Outcomes{Unattributed: true})
		}
		if !changesHere {
			continue
		}
		collected = true
		ch, err := cs.col.CollectAll(cs.match)
		if err != nil {
			errs = append(errs, err)
			ch = &claudecodechanges.Stats{Outcomes: storage.Outcomes{Unattributed: true}}
		}
		note(config.AdapterChanges+":"+cs.src, familyClaudeCode, false, &ch.Outcomes)
		errs = append(errs, ch.Errors...)
		landed += ch.SourcesLanded
		records += ch.Records
		sessionsSeen += ch.Sessions
		pending += ch.Pending
		conflicts += ch.Conflicts
		busy += ch.Busy
		for _, id := range ch.Changed {
			changed[id] = true
		}
		retired = append(retired, ch.Retired...)
	}

	// Kiro may not be installed, or not have run on its V3 engine yet, and
	// the next pass looks again.
	kiroHere := false
	if r.kiroCol != nil {
		var kerr error
		if kiroHere, kerr = present(r.kiroSource, true); kerr != nil {
			errs = append(errs, kerr)
			note(config.AdapterKiroLocal, familyKiro, true, &storage.Outcomes{Unattributed: true})
		}
	}
	if kiroHere {
		collected = true
		ks, err := r.kiroCol.CollectAll(r.kiroMatch)
		if err != nil {
			errs = append(errs, err)
			ks = &kiro.Stats{Outcomes: storage.Outcomes{Unattributed: true}}
		}
		note(config.AdapterKiroLocal, familyKiro, true, &ks.Outcomes)
		errs = append(errs, ks.Errors...)
		landed += ks.SourcesLanded
		records += ks.Records
		sessionsSeen += ks.Sessions
		pending += ks.Pending
		conflicts += ks.Conflicts
		busy += ks.Busy
		for _, id := range ks.Changed {
			changed[id] = true
		}
		retired = append(retired, ks.Retired...)
		// Sessions that are there and are not read are said once, and
		// again when the count changes, not on every pass.
		if said := strings.Join(notCollected(ks.Skipped), "\n"); said != r.kiroSkipped {
			r.kiroSkipped = said
			for _, line := range notCollected(ks.Skipped) {
				fmt.Printf("not read : %s: %s\n", config.AdapterKiroLocal, line)
			}
		}
	}

	// Codex may not be installed, or not have run yet, and the next pass
	// looks again.
	codexHere := false
	if r.codexCol != nil {
		var xerr error
		if codexHere, xerr = present(r.codexSource, true); xerr != nil {
			errs = append(errs, xerr)
			note(config.AdapterCodexLocal, familyCodex, true, &storage.Outcomes{Unattributed: true})
		}
	}
	if codexHere {
		collected = true
		xs, err := r.codexCol.CollectAll(r.codexMatch)
		if err != nil {
			errs = append(errs, err)
			xs = &codex.Stats{Outcomes: storage.Outcomes{Unattributed: true}}
		}
		note(config.AdapterCodexLocal, familyCodex, true, &xs.Outcomes)
		errs = append(errs, xs.Errors...)
		landed += xs.SourcesLanded
		records += xs.Records
		sessionsSeen += xs.Sessions
		pending += xs.Pending
		conflicts += xs.Conflicts
		busy += xs.Busy
		for _, id := range xs.Changed {
			changed[id] = true
		}
		retired = append(retired, xs.Retired...)
		// Said once, and again when the count changes, as for Kiro.
		if said := strings.Join(codexNotCollected(xs.Skipped), "\n"); said != r.codexSkipped {
			r.codexSkipped = said
			for _, line := range codexNotCollected(xs.Skipped) {
				fmt.Printf("not read : %s: %s\n", config.AdapterCodexLocal, line)
			}
		}
	}

	// The provider bodies come after the transcripts, so a response the
	// transcripts are the only evidence for finds its session in this pass.
	providerHere := false
	if r.provider != nil {
		var perr error
		if providerHere, perr = present(r.providerSource, true); perr != nil {
			errs = append(errs, perr)
			note(config.AdapterClaudeCodeProvider, familyClaudeCode, false, &storage.Outcomes{Unattributed: true})
		}
	}
	if providerHere {
		collected = true
		projects := r.colSource
		if projects == "" {
			projects, _ = claudecode.ResolveSourceRoot("")
		}
		ps, err := r.provider.CollectAll(providerFilter(r.providerAd, projects, r.zone))
		if err != nil {
			errs = append(errs, err)
			ps = &claudecodeprovider.Stats{Outcomes: storage.Outcomes{Unattributed: true}}
		}
		note(config.AdapterClaudeCodeProvider, familyClaudeCode, false, &ps.Outcomes)
		errs = append(errs, ps.Errors...)
		landed += ps.SourcesLanded
		records += ps.Records
		sessionsSeen += ps.Sessions
		pending += ps.Pending
		conflicts += ps.Conflicts
		busy += ps.Busy
		waiting, unreadable = ps.Waiting, ps.Unreadable
		retired = append(retired, ps.Retired...)
		for _, id := range ps.Changed {
			changed[id] = true
		}
	}

	if r.langsmith != nil {
		collected = true
		landedRuns, err := r.langsmith.Collect()
		if err != nil {
			errs = append(errs, err)
		}
		landed += landedRuns.Files
		records += landedRuns.Records
		sessionsSeen += len(landedRuns.Sessions)
		dropped = landedRuns.Dropped
		for _, id := range landedRuns.Sessions {
			changed[id] = true
		}
		retired = append(retired, landedRuns.Retired...)
	}
	r.sayRetired(retired)
	// The sources of each family are named even when nothing of them ran,
	// so a session is known by the source of its transcripts.
	note(config.AdapterClaudeCodeLocal, familyClaudeCode, true, nil)
	note(config.AdapterKiroLocal, familyKiro, true, nil)
	note(config.AdapterCodexLocal, familyCodex, true, nil)
	r.noteOutcomes(sources)

	// What this pass landed, plus whatever an earlier pass could not take
	// the lock for or failed to parse.
	for id := range r.retry {
		changed[id] = true
	}
	// Another process can land a session's files and stop before it parses
	// them; nothing local moves, and the session would wait for ever. With
	// the judge policy on, a session whose newest landed file is not the
	// one its last parse reached is parsed again.
	if r.policy != nil {
		for id, f := range r.judgeFacts() {
			if _, landed, err := storage.Collected(r.zone, id); err == nil && landed != f.Landed {
				changed[id] = true
			}
		}
	}
	for id := range r.unparsed {
		changed[id] = true
	}
	r.retry = map[string]bool{}
	var sessions []string
	for id := range changed {
		sessions = append(sessions, id)
	}
	sort.Strings(sessions)
	if r.full {
		if all, lerr := sessionDirs(r.zone.Root()); lerr != nil {
			errs = append(errs, lerr)
		} else {
			sessions = all
		}
	}
	if r.deriver != nil && collected {
		// The first pass derives history once. A later pass derives what
		// either adapter moved, what waited on a lock, and what either the
		// deriver or removal left for another pass.
		var scope []string
		if !r.full {
			scope = deriveScope(changed, r.derive, r.deferred)
		}
		if ms, derr := r.deriver.Pass(scope); derr != nil {
			errs = append(errs, derr)
			// A failed state save leaves the whole pass to be retried.
			if r.deferred == nil {
				r.deferred = map[string]bool{}
			}
			for _, id := range sessions {
				r.deferred[id] = true
			}
		} else {
			errs = append(errs, ms.Errors...)
			r.deferred = map[string]bool{}
			for _, id := range ms.PendingSessions {
				r.deferred[id] = true
			}
			sayUnread(ms.Unread)
		}
	}
	rounds := 0
	for _, id := range sessions {
		written := 0
		res, perr := parseToIndex(r.zone, id, r.maxRound, &written)
		if perr != nil {
			// Another process holds the chain. Nothing is wrong and nothing
			// is lost: whoever holds it is writing the same round, and the
			// next pass reads it. The landing step counts the same thing as
			// busy rather than as an error, and a pass must not exit
			// non-zero because two of them ran at once.
			if errors.Is(perr, storage.ErrChainBusy) || errors.Is(perr, storage.ErrSessionBusy) {
				busy++
				r.retry[id] = true
				r.noteParse(id, false)
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", id, perr))
			r.unparsed[id] = true
			r.noteParse(id, false)
			continue
		}
		delete(r.unparsed, id)
		r.noteParse(id, !res.More)
		if res.Changed() || written > 0 {
			rounds += written
			// The server caches a folded conversation. A new round has to
			// reach the next reader.
			if r.srv != nil {
				r.srv.Forget(id)
			}
		}
	}
	r.full = false

	// Send what is now on disk. The push comes last, so a pass ships the
	// rounds it has just written rather than leaving them for the next one.
	pushed := ""
	switch {
	case r.pusher == nil:
	case time.Now().Before(r.pushAfter):
		// The receiver asked to be left alone for longer than one period.
		// Landing and parsing carry on; only the sending waits.
		pushed = fmt.Sprintf(" push-held=%s", time.Until(r.pushAfter).Round(time.Second))
	default:
		ps, perr := r.pusher.Pass()
		if errors.Is(perr, storage.ErrExportBusy) {
			// Another pipeline over this root is sending. A pass that comes
			// round again leaves it to that one; a single pass cannot, since
			// the other pass may have listed its work before this one landed.
			busy++
			if r.last {
				errs = append(errs, fmt.Errorf("another pass held the export state; nothing was sent"))
			}
			break
		}
		if perr != nil {
			errs = append(errs, perr)
			break
		}
		errs = append(errs, ps.Errors...)
		if ps.Files > 0 || ps.Metrics > 0 {
			pushed = fmt.Sprintf(" pushed=%d metrics=%d", ps.Files, ps.Metrics)
		}
		if r.last && ps.Deferred > 0 {
			errs = append(errs, fmt.Errorf("%d round(s) were still being written and were not sent", ps.Deferred))
		}
		if ps.Rejected > 0 {
			// The receiver took the request and dropped records inside it.
			// They are marked sent and never go again, so the only place
			// this can be seen is here.
			pushed += fmt.Sprintf(" rejected=%d", ps.Rejected)
			errs = append(errs, fmt.Errorf("the receiver rejected %d record(s); they are not sent again", ps.Rejected))
		}
		if ps.Throttled && ps.RetryAfter > 0 {
			r.pushAfter = time.Now().Add(ps.RetryAfter)
		}
		for _, h := range ps.Held {
			errs = append(errs, heldError(h))
		}
	}
	// Remove what a scenario build marked and what is proved sent. It runs
	// after the push, so a session can be sent and removed in one pass, and
	// before the checks below, so the status the page records includes it.
	removed := 0
	var kept []remove.Kept
	if r.remover != nil && r.scenarioLock != nil {
		res := r.remover.Pass(r.removeInput())
		errs = append(errs, res.Errors...)
		kept = res.Kept
		removed = len(res.Removed)
		for _, id := range res.Removed {
			// The page caches a folded conversation. A session carried in
			// retry would be parsed again, and a parse of nothing is quiet,
			// but there is nothing left to wait for.
			if r.srv != nil {
				r.srv.Forget(id)
			}
			delete(r.retry, id)
			delete(r.unparsed, id)
			delete(r.deferred, id)
		}
		r.derive = map[string]bool{}
		for _, id := range res.DeriveNext {
			r.derive[id] = true
		}
	}
	// Remove what has been idle for longer than the retention. It runs after
	// the push, so what a session sends this pass goes before its files are
	// removed. A scenario root has its own removal, above.
	retained := 0
	if r.retention != nil && r.scenarioLock == nil {
		res := r.retention.Pass(retention.Input{Busy: r.removeInput().Busy})
		errs = append(errs, res.Errors...)
		retained = res.Files
		retiredNow += len(res.Retired)
		r.forget(res.Removed)
		r.forget(res.Retired)
	}
	if r.last && len(r.retry) > 0 {
		// No pass follows, so these are not deferred, they are unparsed.
		errs = append(errs, fmt.Errorf("%d session(s) were held by another builder and are not parsed", len(r.retry)))
	}
	// The same test the collectors use for a complete pass: anything left
	// behind here is reported, and a single pass exits non-zero for it.
	if pending > 0 {
		errs = append(errs, fmt.Errorf("%d source(s) still had data when the per-pass limit was reached", pending))
	}
	if conflicts > 0 {
		errs = append(errs, fmt.Errorf("%d source(s) were rotated, truncated or rewritten behind the cursor; collection stopped for them", conflicts))
	}

	now := time.Now()
	st.Refreshing = false
	st.LastRefresh = now.UnixMilli()
	if st.Mode == config.ModeWatch {
		st.NextRefresh = now.Add(r.interval).UnixMilli()
	}
	st.Landed, st.Records, st.Rounds = landed, records, rounds
	st.TookMS = now.Sub(start).Milliseconds()
	if len(errs) > 0 {
		st.LastError = errors.Join(errs...).Error()
	}
	r.setStatus(st)

	// A quiet pass every few seconds is not worth a line. The first one and
	// any that changed, removed or failed are.
	if removed > 0 {
		pushed += fmt.Sprintf(" removed=%d", removed)
	}
	if retained > 0 {
		pushed += fmt.Sprintf(" retention=%d", retained)
	}
	if retiredNow > 0 {
		pushed += fmt.Sprintf(" retired=%d", retiredNow)
	}
	bodies := waiting != r.waiting || unreadable != r.unreadable
	r.waiting, r.unreadable = waiting, unreadable
	if first || landed > 0 || rounds > 0 || busy > 0 || pushed != "" || len(errs) > 0 || bodies || dropped > 0 {
		contended := ""
		if busy > 0 {
			// Two writers on one root is a supported setup, so this is a
			// number to read, not an error. It says how much of this pass
			// the other one was already doing.
			contended = fmt.Sprintf(" busy=%d", busy)
		}
		if waiting > 0 || unreadable > 0 || bodies {
			// Provider bodies no session claims yet, and files that are not a
			// body. Neither fails the pass, and both are said.
			contended += fmt.Sprintf(" bodies_waiting=%d bodies_unreadable=%d", waiting, unreadable)
		}
		if dropped > 0 {
			// Runs whose conversation was forgotten or never came, said every
			// pass that drops one: none is an error, and each is evidence
			// that is not kept.
			contended += fmt.Sprintf(" runs_not_collected=%d", dropped)
		}
		fmt.Printf("[%s] refreshed: sessions=%d landed=%d records=%d rounds=%d%s%s (%s)\n",
			now.Format("15:04:05"), sessionsSeen, landed, records, rounds, contended, pushed,
			now.Sub(start).Round(time.Millisecond))
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "  error: %v\n", e)
		}
	}
	// A marked session kept for a reason a person has to act on. Each reason
	// is said once per process, whether or not the pass line is printed. None
	// is an error: a root that keeps a session it cannot prove sent is doing
	// what it should.
	for _, k := range kept {
		who := k.Session
		if who == "" {
			who = "every marked session"
		}
		fmt.Fprintf(os.Stderr, "  kept: %s: %s\n", who, k.Reason)
	}
	return errors.Join(errs...)
}

// setStatus records the pass for the page, when there is one.
func (r *refresher) setStatus(st view.Status) {
	if r.srv != nil {
		st.RetentionWarning = strings.Join(r.retentionWarnings, "\n")
		r.srv.SetStatus(st)
	}
}

// deriveScope combines the sessions that moved with those waiting for
// another derivation. Empty means every session, as on a quiet pass.
func deriveScope(groups ...map[string]bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, group := range groups {
		for id := range group {
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// loop runs passes one interval apart, forever. A pass that fails is
// reported by the pass itself and the next one tries again.
func (r *refresher) loop() {
	for {
		if r.ctx != nil {
			select {
			case <-time.After(r.interval):
			case <-r.ctx.Done():
				return
			}
		} else {
			time.Sleep(r.interval)
		}
		_ = r.pass()
		r.judge()
	}
}

// judge gives the policy its turn after a watching pass.
func (r *refresher) judge() {
	if r.policy == nil || r.ctx == nil || r.ctx.Err() != nil {
		return
	}
	r.policy.Tick(r.ctx)
}

// lockForPass takes the root lock for a watching pass. With the judge policy
// on, a run in this process holds the root while it writes a stage, and the
// pass waits that out rather than skip its period.
func (r *refresher) lockForPass(root string) (*storage.SessionLock, error) {
	if r.policy == nil || r.ctx == nil {
		return storage.LockRoot(root)
	}
	return storage.LockRootAfterGate(r.ctx, root)
}

// sayUnread says, for each session, how many distinct execution observations
// its skeletons keep that no pass counted. A skeleton says neither whether one
// was an MCP call nor why it was not counted, so the line says what is there,
// not what was lost. None is an error.
func sayUnread(unread map[string]int) {
	sessions := make([]string, 0, len(unread))
	for id := range unread {
		sessions = append(sessions, id)
	}
	sort.Strings(sessions)
	for _, id := range sessions {
		fmt.Fprintf(os.Stderr, "  metrics: %s: %d execution observations lack retained details; their MCP metrics cannot be derived\n",
			id, unread[id])
	}
}

// sayRetired says, once a process for each retired session, that a collector
// found evidence of it and did not collect it. A source the runtime still
// holds is found on every pass, and the same line on every pass would make
// the other lines of the log hard to find.
func (r *refresher) sayRetired(retired []string) {
	sort.Strings(retired)
	for _, id := range retired {
		if r.saidRetired[id] {
			continue
		}
		if r.saidRetired == nil {
			r.saidRetired = map[string]bool{}
		}
		r.saidRetired[id] = true
		fmt.Fprintf(os.Stderr, "  retired: %s: found and not collected; a retired session is never collected again\n", id)
	}
}
