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
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
	"github.com/apache/skywalking-ai-sessionizer/internal/config"
)

// cmdSourcesCodex lists the Codex sessions the adapter can see, and what it
// sees and does not collect.
func cmdSourcesCodex(cfg *config.Config, ad config.Adapter, _ bool) error {
	if err := printSourceRetention(cfg, ad); err != nil {
		return err
	}
	root, err := codex.ResolveSourceRoot(ad.SourceRoot)
	if err != nil {
		return err
	}
	all, skipped, warnings, err := codex.Discover(root)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "warning: %v\n", w)
	}
	m := codex.NewMatcher(ad.Include, ad.Exclude)
	var sessions []codex.Session
	for _, s := range all {
		if m.Match(s) {
			sessions = append(sessions, s)
		}
	}
	fmt.Printf("\ncodex root : %s\n", root)
	if n := len(all) - len(sessions); n > 0 {
		fmt.Printf("filtered   : %d session(s) excluded by config\n", n)
	}
	for _, line := range codexNotCollected(skipped) {
		fmt.Printf("not read   : %s\n", line)
	}
	if len(sessions) == 0 {
		fmt.Println("no sessions; Codex is not installed, or has not run yet")
		return nil
	}
	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tTHREADS\tDIRECTORY")
	threads := 0
	for _, s := range sessions {
		threads += len(s.Sources)
		fmt.Fprintf(tw, "%s\t%d\t%s\n", s.ID, len(s.Sources), s.Cwd)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\n%d session(s), %d thread(s)\n", len(sessions), threads)
	ids := make([]string, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.ID)
	}
	return sayRetired(cfg, ids)
}

// codexNotCollected says, one line each, what Codex wrote that this adapter
// does not read and why.
func codexNotCollected(s codex.Skipped) []string {
	var out []string
	if s.Compressed > 0 {
		out = append(out, fmt.Sprintf("%d thread file(s) Codex compressed; it compresses a file not written for seven days, and writes it back when the thread is taken up again", s.Compressed))
	}
	if s.Archived > 0 {
		out = append(out, fmt.Sprintf("%d thread file(s) under archived_sessions; a thread a person archived is not collected", s.Archived))
	}
	if s.WithoutFirst > 0 {
		out = append(out, fmt.Sprintf("%d thread file(s) of a session whose first thread is not there; a person archived it, and a session is collected with its first thread or not at all", s.WithoutFirst))
	}
	if s.Older > 0 {
		out = append(out, fmt.Sprintf("%d thread file(s) a Codex before 0.180 began, or whose header gives no version that can be read; a thread is read from Codex 0.180", s.Older))
	}
	if s.Unreadable > 0 {
		out = append(out, fmt.Sprintf("%d thread file(s) whose first line is not a header that names the file's thread and its session, or was never finished", s.Unreadable))
	}
	if s.Own > 0 {
		out = append(out, fmt.Sprintf("%d session(s) that started inside the storage root: a judge evaluator's, never collected", s.Own))
	}
	if s.Unresolved > 0 {
		out = append(out, fmt.Sprintf("%d session(s) whose directory cannot be resolved, so whether it is inside the storage root is not known; tried again on the next pass", s.Unresolved))
	}
	if s.Misnamed > 0 {
		out = append(out, fmt.Sprintf("%d file(s) named as a thread's file is, whose name does not give one thread's id; a later Codex names the file of a thread taken back so", s.Misnamed))
	}
	return out
}
