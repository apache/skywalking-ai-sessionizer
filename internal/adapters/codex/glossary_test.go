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
	"github.com/apache/skywalking-ai-sessionizer/pkg/model"
)

// Every name the model can emit has an entry, including the ones saying
// Codex has no word for it or that this adapter does not read it.
func TestGlossaryCoversTheWholeVocabulary(t *testing.T) {
	g := codex.Glossary()
	if g.Dialect != codex.Dialect {
		t.Fatalf("the glossary is of %q, want %q", g.Dialect, codex.Dialect)
	}
	var missing []string
	for _, name := range model.Vocabulary() {
		if _, ok := g.Lookup(name); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d name(s) have no term:\n  %v", len(missing), missing)
	}
}

// A term that names something in Codex's files says where, so a reader can go
// and look. One that names nothing says why in its note.
func TestGlossaryTermsSayWhereOrWhy(t *testing.T) {
	for _, term := range codex.Glossary().Terms() {
		if term.Native != "" && term.Where == "" {
			t.Errorf("%s is called %q and no place is given", term.Unified, term.Native)
		}
		if term.Native == "" && term.Note == "" {
			t.Errorf("%s has no native name and no note saying why", term.Unified)
		}
	}
}
