package rules

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/require"
)

func TestRequestRedirectLocation(t *testing.T) {
	tests := []struct {
		name string
		rule RequestRedirect
		want string
	}{
		{
			name: "default https port is left out",
			rule: RequestRedirect{SSLRedirect: true, RedirectPort: 443},
			want: "https://%[hdr(host),field(1,:)]%[capture.req.uri]",
		},
		{
			name: "other https port is kept",
			rule: RequestRedirect{SSLRedirect: true, RedirectPort: 8443},
			want: "https://%[hdr(host),field(1,:)]:8443%[capture.req.uri]",
		},
		{
			name: "host redirect over http",
			rule: RequestRedirect{Host: "example.com"},
			want: "http://example.com%[capture.req.uri]",
		},
		{
			name: "host redirect over https",
			rule: RequestRedirect{Host: "example.com", SSLRequest: true},
			want: "https://example.com%[capture.req.uri]",
		},
	}
	frontend := &models.Frontend{FrontendBase: models.FrontendBase{Name: "http", Mode: "http"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &orderingTestClient{}
			require.NoError(t, tt.rule.Create(client, frontend, ""))
			require.Len(t, client.frontendRules["http"], 1)
			got := client.frontendRules["http"][0]
			// A location redirect, unlike a scheme one, never copies the client port.
			require.Equal(t, "location", got.RedirType)
			require.Equal(t, tt.want, got.RedirValue)
		})
	}
}
