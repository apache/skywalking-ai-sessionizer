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

package sessiondata_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/apache/skywalking-ai-sessionizer/pkg/sessiondata"
)

// Every code has a sentence, and the format page gives the same one. A code
// with no sentence would be shown to a reader as the code.
func TestEveryReasonHasItsWords(t *testing.T) {
	page, err := os.ReadFile("../../docs/en/formats/session-data.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{
		sessiondata.WhyProviderVerifies, sessiondata.WhyProviderRedacted, sessiondata.WhyProviderEncrypted,
		sessiondata.WhyInEarlierTurns, sessiondata.WhyInModelCall, sessiondata.WhyNotUTF8,
	} {
		text := sessiondata.WhyText(code)
		if text == code || !strings.Contains(text, " ") {
			t.Errorf("%s has no sentence: %q", code, text)
		}
		if row := "| `" + code + "` | " + text + " |"; !strings.Contains(string(page), row) {
			t.Errorf("the format page has no row %q", row)
		}
	}
}

// A file landed before the codes holds the sentence, and an adapter outside
// this project may give its own reason. Both are shown as they came.
func TestAReasonThatIsNoCodeIsLeftAsItIs(t *testing.T) {
	for _, why := range []string{"a provider verifies it; a reader cannot read it", "a reason of its own", ""} {
		if got := sessiondata.WhyText(why); got != why {
			t.Errorf("WhyText(%q) = %q", why, got)
		}
	}
}

// A reader is given the words, and the landed record keeps its code.
func TestInWordsLeavesTheRecordAlone(t *testing.T) {
	landed := []sessiondata.Drop{
		{What: "reasoning signature", Bytes: 588, Why: sessiondata.WhyProviderVerifies},
		{What: "something else", Bytes: 2, Why: "a reason of its own"},
	}
	got := sessiondata.InWords(landed)
	want := []sessiondata.Drop{
		{What: "reasoning signature", Bytes: 588, Why: "a provider verifies it; a reader cannot read it"},
		{What: "something else", Bytes: 2, Why: "a reason of its own"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("in words: %+v", got)
	}
	if landed[0].Why != sessiondata.WhyProviderVerifies {
		t.Fatalf("the landed record was changed: %+v", landed[0])
	}
	if sessiondata.InWords(nil) != nil {
		t.Fatal("a record with nothing dropped was given a list")
	}
}
