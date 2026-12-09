// Copyright 2019 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package utils

import "sync"

var onceKeys sync.Map

// Once runs fn only the first time a key is seen, per app run.
// Concurrent duplicate calls are dropped; exactly one fn runs per key.
func Once(key string, fn func()) {
	OnceKey(key, fn)
}

// OnceKey is Once with an arbitrary comparable key.
// Callers that would build the string key by concatenating parts, and would then
// allocate on every call, pass a struct instead: the hot path stays allocation
// free while the key keeps holding everything that makes the decision unique.
func OnceKey(key any, fn func()) {
	if _, loaded := onceKeys.LoadOrStore(key, struct{}{}); !loaded {
		fn()
	}
}
