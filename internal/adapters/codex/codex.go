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

// Package codex implements the codex-local adapter: a pull collector that
// reads the session files Codex writes on disk.
//
// It requires no configuration of Codex and no cooperation from the running
// agent. Because it reads what is on disk, it also reads a thread written
// before it was installed, while that thread's file is still plain: Codex
// compresses a file seven days after its last record, and a compressed file
// is not read.
//
// Codex writes one file per thread under its home directory, as JSON lines.
// A thread is read when Codex 0.180 or a later Codex began its file, see
// minMinor. The shapes of the records were measured on Codex 0.145 to 0.174
// as well.
package codex

import (
	"os"
	"path/filepath"
)

// Name is the adapter identifier used in configuration and in landed headers.
const Name = "codex-local"

// Version is the adapter's contract version, recorded in landed headers so a
// bundle can be interpreted against the adapter that produced it.
const Version = "0.1.0"

// Dialect names the schema the records were read as.
const Dialect = "codex/1"

// RuntimeName is the runtime a landed Codex session came from, the service a
// push names it under.
const RuntimeName = "Codex"

// homeEnv is the environment variable Codex reads for its home directory.
const homeEnv = "CODEX_HOME"

// ResolveSourceRoot determines where Codex keeps its home directory, the
// directory that holds its sessions directory.
//
// Resolution order: an explicit override, then CODEX_HOME, then the default,
// ~/.codex. Codex itself reads CODEX_HOME and falls back to ~/.codex, and it
// takes an empty CODEX_HOME for none, so the same is done here. A person who
// moved Codex's home is then found without any configuration.
//
// The directory is not required to exist. Codex may not have run yet, and
// discovery reports a home with no sessions as holding none.
func ResolveSourceRoot(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	if dir := os.Getenv(homeEnv); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}
