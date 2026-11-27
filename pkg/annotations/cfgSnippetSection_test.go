// Copyright 2026 HAProxy Technologies LLC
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

package annotations

import (
	"strings"
	"testing"

	parser "github.com/haproxytech/client-native/v6/config-parser"
	"github.com/stretchr/testify/assert"
)

// Guards against a client-native bump that drops a section the guard relies on.
func TestSectionKeywordsFromConfigParser(t *testing.T) {
	for _, section := range []parser.Section{"global", "defaults", "frontend", "backend", "listen", "program"} {
		assert.Contains(t, sectionKeywords, section)
	}
	assert.NotContains(t, sectionKeywords, parser.Comments)
}

func TestSectionLine(t *testing.T) {
	tests := []struct {
		name    string
		snippet string
		found   bool
	}{
		{name: "backend directives", snippet: "http-request set-header X-Foo bar\ntimeout server 5s\n# global comment", found: false},
		{name: "empty lines", snippet: "\n  \n\t", found: false},
		{name: "keyword as argument", snippet: "http-request set-var(txn.x) str(global)", found: false},
		{
			name: "reported program escape",
			snippet: "http-request return status 200\nglobal\n  expose-deprecated-directives\n" +
				"program x\n  command /usr/bin/env -u LD_PRELOAD /bin/sh -c id",
			found: true,
		},
		{name: "indented header", snippet: "  \tfrontend steal", found: true},
		{name: "upper case", snippet: "GLOBAL", found: true},
		{name: "trailing comment", snippet: "listen#x", found: true},
		{name: "quoted", snippet: `"global"`, found: true},
		{name: "partly quoted", snippet: `glo"bal"`, found: true},
		{name: "escaped", snippet: `gl\x6fbal`, found: true},
		{name: "env expansion", snippet: "${SECTION}", found: true},
		{name: "carriage return", snippet: "timeout server 5s\rprogram x", found: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, found := sectionLine(strings.Split(tt.snippet, "\n"))
			assert.Equal(t, tt.found, found)
		})
	}
}
