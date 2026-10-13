package models

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"testing"
)

func TestScopeGrantValidationAndEmptyDenyAll(t *testing.T) {
	e := primitive.NewObjectID()
	require.False(t, (&ResourceAccessScope{}).AllowsEnvironment(e))
	for _, grant := range []EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{}}, {EnvironmentID: e.Hex(), Namespaces: []string{"*"}}, {EnvironmentID: e.Hex(), Namespaces: []string{"apps", "apps"}}, {EnvironmentID: strings.ToUpper(e.Hex()), Namespaces: []string{"apps"}}, {EnvironmentID: primitive.NilObjectID.Hex(), Namespaces: []string{"apps"}}} {
		require.Error(t, (&ResourceAccessScope{Environments: []EnvironmentNamespaceGrant{grant}}).Validate())
	}
}
func TestTokenNamespacesEmptyPresentNullMalformedAndUnknownRejected(t *testing.T) {
	for _, raw := range []string{`{"namespaces":null}`, `{"future":true}`} {
		var request CreateAPITokenRequest
		require.Error(t, json.Unmarshal([]byte(raw), &request))
	}
	for _, raw := range []string{`{"namespaces":[]}`, `{"namespaces":["*"]}`, `{"namespaces":["apps","apps"]}`, `{"namespaces":["apps",""]}`} {
		var request CreateAPITokenRequest
		require.NoError(t, json.Unmarshal([]byte(raw), &request))
		require.Error(t, ValidateNamespaceRestrictions(request.Namespaces))
	}
	var request CreateAPITokenRequest
	require.NoError(t, json.Unmarshal([]byte(`{"name":"legacy"}`), &request))
	require.Nil(t, request.Namespaces)
}
