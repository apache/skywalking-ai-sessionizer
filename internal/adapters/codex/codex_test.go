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
	"path/filepath"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/internal/adapters/codex"
)

// The source root follows Codex's own rule for its home directory, so a home
// that was moved with CODEX_HOME is found without configuration. An override
// in the configuration is a person's explicit choice and comes first.
func TestResolveSourceRoot(t *testing.T) {
	home := t.TempDir()
	moved := t.TempDir()
	override := t.TempDir()

	cases := []struct {
		name     string
		override string
		env      string
		want     string
	}{
		{name: "default", want: filepath.Join(home, ".codex")},
		{name: "environment", env: moved, want: moved},
		{name: "override before environment", override: override, env: moved, want: override},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("CODEX_HOME", c.env)
			got, err := codex.ResolveSourceRoot(c.override)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("source root = %q, want %q", got, c.want)
			}
		})
	}
}

// A relative path is resolved once, when it is read. A collector that changed
// its working directory would otherwise read another directory later.
func TestResolveSourceRootIsAbsolute(t *testing.T) {
	t.Setenv("CODEX_HOME", "relative-home")
	got, err := codex.ResolveSourceRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("source root = %q, want an absolute path", got)
	}
}
