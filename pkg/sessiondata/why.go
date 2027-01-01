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

package sessiondata

// The reasons a dropped entry gives, as the codes a record lands them by.
//
// A reason was landed as a whole sentence, and there are only a few: in a
// measured root of 1,274 landed files, all 44,562 dropped entries held the
// same one. So a record lands a short code and a reader looks the sentence
// up. The sentence is then written in one place, where it can be corrected
// or given in another language without landing anything again.
const (
	// WhyProviderVerifies is content a provider checks when it is handed
	// back, such as the signature of a thought.
	WhyProviderVerifies = "provider_verifies"
	// WhyProviderRedacted is content the provider returned in a form only
	// it can read.
	WhyProviderRedacted = "provider_redacted"
	// WhyProviderEncrypted is content the provider returned encrypted, to be
	// handed back as it came, such as a thought of which only a summary is
	// in plain words.
	WhyProviderEncrypted = "provider_encrypted"
	// WhyInEarlierTurns is the history a turn was given, which the turns
	// that produced it already landed.
	WhyInEarlierTurns = "in_earlier_turns"
	// WhyInModelCall is content a wrapping run repeats from the model call
	// inside it.
	WhyInModelCall = "in_model_call"
	// WhyNotUTF8 is the data of a part taken out because it held a byte
	// that is not valid UTF-8.
	WhyNotUTF8 = "not_utf8"
)

// whyText is each code's reason in words.
var whyText = map[string]string{
	WhyProviderVerifies:  "a provider verifies it; a reader cannot read it",
	WhyProviderRedacted:  "the provider redacted it; a reader cannot read it",
	WhyProviderEncrypted: "the provider encrypted it; a reader cannot read it",
	WhyInEarlierTurns:    "earlier turns already carry these messages",
	WhyInModelCall:       "a graph's own run repeats content its model call already carries",
	WhyNotUTF8:           "it holds a byte that is not valid UTF-8, which no landed line may hold",
}

// WhyText returns a dropped entry's reason in words.
//
// A value that is no code is returned as it came. A file landed before the
// codes holds the sentence itself, and landed files are never written again.
// An adapter outside this project may also give a reason of its own.
func WhyText(why string) string {
	if text, ok := whyText[why]; ok {
		return text
	}
	return why
}

// InWords returns the entries with each reason in words, for a reader that
// shows them. The entries given are not changed: they are a landed record's.
func InWords(dropped []Drop) []Drop {
	if len(dropped) == 0 {
		return dropped
	}
	out := make([]Drop, len(dropped))
	for i, d := range dropped {
		d.Why = WhyText(d.Why)
		out[i] = d
	}
	return out
}
