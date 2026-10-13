package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/KubeOrch/core/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"strings"
	"testing"
)

type scopeRouteResolver struct {
	app *models.Application
	env *models.Environment
	err error
}

func (r scopeRouteResolver) GetApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error) {
	return r.app, r.err
}
func (r scopeRouteResolver) GetEnvironment(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Environment, error) {
	return r.env, r.err
}
func (r scopeRouteResolver) ResolvePlanApplication(context.Context, primitive.ObjectID, primitive.ObjectID) (*models.Application, error) {
	return r.app, r.err
}
func TestSessionScopeEnforcesPersistedApplicationAndEveryBodyNamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w, u, e, id := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	scope := &models.ResourceAccessScope{Environments: []models.EnvironmentNamespaceGrant{{EnvironmentID: e.Hex(), Namespaces: []string{"apps", "default"}}}}
	template := func(ns string) map[string]any {
		return map[string]any{"nodes": []any{map[string]any{"type": "configmap", "data": map[string]any{"templateValues": map[string]any{"Name": "example", "Namespace": ns}}}}}
	}
	for _, test := range []struct {
		name, method, path string
		saved, body        map[string]any
		env                primitive.ObjectID
		storageError       bool
		status             int
	}{
		{name: "allowed read", method: "GET", path: "/applications/:applicationId", saved: template("apps"), status: 204},
		{name: "canonical template denied read", method: "GET", path: "/applications/:applicationId", saved: template("private"), status: 403},
		{name: "canonical template denied export", method: "GET", path: "/applications/:applicationId/manifests", saved: template("private"), status: 403},
		{name: "unknown state data", method: "GET", path: "/applications/:applicationId", saved: map[string]any{"nodes": []any{}, "secret": map[string]any{"Namespace": "private"}}, status: 403},
		{name: "spoofed environment identity", method: "GET", path: "/applications/:applicationId", saved: map[string]any{"nodes": []any{}, "environmentId": primitive.NewObjectID().Hex()}, status: 403},
		{name: "spoofed application identity", method: "GET", path: "/applications/:applicationId", saved: map[string]any{"nodes": []any{}, "applicationId": primitive.NewObjectID().Hex()}, status: 403},
		{name: "wrong persisted environment", method: "GET", path: "/applications/:applicationId", saved: template("apps"), env: primitive.NewObjectID(), status: 403},
		{name: "storage failure", method: "GET", path: "/applications/:applicationId", saved: template("apps"), storageError: true, status: 403},
		{name: "create allowed", method: "POST", path: "/applications", body: map[string]any{"environmentId": e.Hex(), "desiredState": template("apps")}, status: 204},
		{name: "create namespace denied", method: "POST", path: "/applications", body: map[string]any{"environmentId": e.Hex(), "desiredState": template("private")}, status: 403},
		{name: "create environment denied", method: "POST", path: "/applications", body: map[string]any{"environmentId": primitive.NewObjectID().Hex(), "desiredState": template("apps")}, status: 403},
		{name: "update namespace denied", method: "PATCH", path: "/applications/:applicationId", saved: template("apps"), body: map[string]any{"desiredState": template("private")}, status: 403},
		{name: "unattributed artifact", method: "GET", path: "/artifacts/:artifactId", status: 403},
		{name: "unattributed plan evidence", method: "POST", path: "/plans", body: map[string]any{"environmentId": e.Hex()}, status: 403},
		{name: "aggregate costs denied", method: "GET", path: "/applications/:applicationId/costs", saved: template("apps"), status: 403},
		{name: "global integration costs denied", method: "GET", path: "/integrations/:integrationId/costs", status: 403},
		{name: "immutable releases unavailable", method: "GET", path: "/applications/:applicationId/releases", saved: template("apps"), status: 403},
		{name: "immutable release detail unavailable", method: "GET", path: "/applications/:applicationId/releases/:releaseId", saved: template("apps"), status: 403},
		{name: "future application child", method: "GET", path: "/applications/:applicationId/future", saved: template("apps"), status: 403},
		{name: "future cluster child", method: "GET", path: "/clusters/:clusterId/future", status: 403},
		{name: "future environment method", method: "DELETE", path: "/environments/:environmentId", status: 403},
		{name: "future unattributed route", method: "GET", path: "/future", status: 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := test.env
			if env.IsZero() {
				env = e
			}
			resolver := scopeRouteResolver{app: &models.Application{ID: id, WorkspaceID: w, EnvironmentID: env, DesiredState: test.saved}, env: &models.Environment{ID: e, WorkspaceID: w}}
			if test.storageError {
				resolver.err = errors.New("storage unavailable")
			}
			membership := stubMembershipResolver{find: func(context.Context, primitive.ObjectID, primitive.ObjectID) (models.Membership, bool, error) {
				return models.Membership{ID: primitive.NewObjectID(), WorkspaceID: w, UserID: u, Role: models.MembershipRoleOperator, Status: models.MembershipStatusActive, AccessScope: scope}, true, nil
			}}
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("userID", u.Hex()) })
			group := router.Group("/v1/api/workspaces/:workspaceId", WorkspaceAuthorizationMiddleware(membership), ResourceScopeMiddleware(resolver))
			called := false
			group.Handle(test.method, test.path, func(c *gin.Context) { called = true; c.Status(204) })
			raw, _ := json.Marshal(test.body)
			path := strings.ReplaceAll(test.path, ":applicationId", id.Hex())
			path = strings.ReplaceAll(path, ":artifactId", id.Hex())
			path = strings.ReplaceAll(path, ":environmentId", e.Hex())
			path = strings.ReplaceAll(path, ":releaseId", id.Hex())
			path = strings.ReplaceAll(path, ":clusterId", id.Hex())
			path = strings.ReplaceAll(path, ":integrationId", id.Hex())
			request := httptest.NewRequest(test.method, "/v1/api/workspaces/"+w.Hex()+path+"?environmentId="+e.Hex(), strings.NewReader(string(raw)))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, test.status, response.Code, response.Body.String())
			require.Equal(t, test.status == 204, called)
		})
	}
}
