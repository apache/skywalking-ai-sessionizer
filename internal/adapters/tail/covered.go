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

package tail

import (
	"errors"
	"fmt"

	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
)

// Covered reports whether an append source is landed to its end: a pass
// would read no line from it now. ok is false with a reason, and no error,
// when a pass would land something. An error means it cannot be told.
//
// It lives beside Append because Append's rules decide the answer, not a
// comparison of inodes. The same bytes under a new identity are a move, not
// new data. A line not yet ended by a newline is left behind by a pass, so a
// source that ends in one is not covered. A 0-byte source with no cursor is
// covered, since there is nothing to land. If those rules change, this
// changes with them.
func Covered(path, rel, cursorPath string, maxBytes int64) (ok bool, reason string, err error) {
	cur, err := storage.LoadCursor(cursorPath, storage.CursorAppend, rel)
	if err != nil {
		return false, "", err
	}
	if cur.State == storage.CursorConflict {
		return false, "", fmt.Errorf("%s conflicts with its cursor, and collection stopped there", rel)
	}
	if maxBytes <= 0 {
		maxBytes = 2 << 20
	}
	chunk, err := Append(path, cur, maxBytes)
	if err != nil {
		if errors.Is(err, ErrSourceGone) {
			return false, "", fmt.Errorf("%s is gone, so whether all of it landed cannot be told", rel)
		}
		return false, "", err
	}
	if len(chunk.Lines) > 0 || int64(chunk.NewOffset) != chunk.Size {
		return false, rel + " is not landed to its end yet", nil
	}
	return true, "", nil
}
