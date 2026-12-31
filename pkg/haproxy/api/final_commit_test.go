package api

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/require"
)

// A generation error must fail the transaction even when other changes moved the hash:
// committing would write a configuration missing the part that failed.
func TestFinalCommitRefusesPartialConfiguration(t *testing.T) {
	c, conf := newTransactionTestClient(t)
	c.backends = map[string]Backend{}
	require.NoError(t, c.APIStartTransaction())
	t.Cleanup(c.APIDisposeTransaction)

	backend := Backend{Used: true}
	backend.Name = "web"
	backend.Mode = "http"
	// client-native has no serialization for an unknown rule type.
	backend.HTTPRequestRuleList = models.HTTPRequestRules{{Type: "unknown"}}
	c.backends["web"] = backend

	require.Error(t, c.APIFinalCommitTransaction())

	_, cfg, err := conf.GetRawConfiguration("", 0)
	require.NoError(t, err)
	require.NotContains(t, cfg, "backend web", "the partial configuration was committed")
}
