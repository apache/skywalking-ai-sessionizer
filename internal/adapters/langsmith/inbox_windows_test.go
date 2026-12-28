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

//go:build windows

package langsmith

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/apache/skywalking-ai-sessionizer/internal/storage"
)

// The move that gives a request its name holds the file with delete access,
// and can hold it for a moment after the name appears. Collection reads the
// request all the same. An ordinary open is refused then, and that stopped the
// pass.
func TestCollectionReadsARequestAMoveStillHolds(t *testing.T) {
	inbox := NewInbox(storage.NewZone(t.TempDir()))
	body := requestBody(1, 1000)
	path, err := inbox.Put("application/json", "POST", "/runs", body, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(holder) }()
	if f, err := os.Open(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		if err == nil {
			_ = f.Close()
		}
		t.Fatalf("an ordinary open was not refused, so this test proves nothing: %v", err)
	}
	waiting, err := inbox.List()
	if err != nil || len(waiting) != 1 {
		t.Fatalf("waiting %d, %v", len(waiting), err)
	}
	if err := inbox.Read(&waiting[0]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(waiting[0].Body, body) {
		t.Fatalf("the body has %d bytes, not the %d that were put", len(waiting[0].Body), len(body))
	}
}
