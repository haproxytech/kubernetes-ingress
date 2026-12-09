package api

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A JSON return_content must reach the HAProxy config quoted: HAProxy strips
// quotes it interprets as its own, so an unquoted body loses its JSON syntax.
func TestHTTPResponseReturnContentKeepsQuotes(t *testing.T) {
	c, conf := newTransactionTestClient(t)
	c.backends = map[string]Backend{}
	require.NoError(t, c.APIStartTransaction())
	c.BackendCreateOrUpdate(models.BackendBase{Name: "test", Mode: "http"})
	status := int64(401)
	contentType := "application/json"
	require.NoError(t, c.HTTPResponseRulesReplace("backend", "test", models.HTTPResponseRules{{
		Type:                "return",
		Cond:                "if",
		CondTest:            "{ status eq 401 }",
		ReturnStatusCode:    &status,
		ReturnContentType:   &contentType,
		ReturnContentFormat: "string",
		ReturnContent:       `{"error":"invalid_client","error_description":"Invalid client or credentials"}`,
	}}))
	require.NoError(t, c.APIFinalCommitTransaction())

	p, err := conf.GetParser("")
	require.NoError(t, err)
	assert.Contains(t, p.String(),
		`http-response return status 401 content-type application/json string '{"error":"invalid_client","error_description":"Invalid client or credentials"}' if { status eq 401 }`)
}

func TestQuoteReturnPayload(t *testing.T) {
	for _, tt := range []struct {
		name    string
		rule    models.HTTPResponseRule
		content string
	}{
		{
			name:    "double quotes are strongly quoted",
			rule:    models.HTTPResponseRule{ReturnContentFormat: "string", ReturnContent: `{"error":"x"}`},
			content: `'{"error":"x"}'`,
		},
		{
			name:    "single quote switches to weak quoting",
			rule:    models.HTTPResponseRule{ReturnContentFormat: "string", ReturnContent: `{"error":"it's bad"}`},
			content: `"{\"error\":\"it's bad\"}"`,
		},
		{
			name:    "already quoted is kept",
			rule:    models.HTTPResponseRule{ReturnContentFormat: "string", ReturnContent: `'{"error":"x"}'`},
			content: `'{"error":"x"}'`,
		},
		{
			name:    "backslash is left to the user",
			rule:    models.HTTPResponseRule{ReturnContentFormat: "string", ReturnContent: `{\"error\":\"x\"}`},
			content: `{\"error\":\"x\"}`,
		},
		{
			name:    "file content is not a payload string",
			rule:    models.HTTPResponseRule{ReturnContentFormat: "file", ReturnContent: "/etc/error.json"},
			content: "/etc/error.json",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rules := quoteReturnPayload(models.HTTPResponseRules{&tt.rule})
			assert.Equal(t, tt.content, rules[0].ReturnContent)
		})
	}
}
