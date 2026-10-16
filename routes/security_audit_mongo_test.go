package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestSecurityAuditMongoProductionAuthSettingsAndLocalOAuth(t *testing.T) {
	uri := os.Getenv("SECURITY_AUDIT_TEST_MONGO_URI")
	if uri == "" {
		uri = os.Getenv("SCOPE_TEST_MONGO_URI")
	}
	if uri == "" {
		t.Skip("set SECURITY_AUDIT_TEST_MONGO_URI to disposable MongoDB")
	}
	t.Setenv("KUBEORCH_DEPLOYMENT_MODE", "community")
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("security_audit_router_" + primitive.NewObjectID().Hex())
	previousDB, previousUsers, previousStates, previousCodes := database.Database, database.UserColl, database.OAuthStateColl, database.OAuthCodeColl
	database.Database, database.UserColl, database.OAuthStateColl, database.OAuthCodeColl = db, db.Collection("users"), db.Collection("oauth_states"), db.Collection("oauth_codes")
	t.Cleanup(func() {
		database.Database, database.UserColl, database.OAuthStateColl, database.OAuthCodeColl = previousDB, previousUsers, previousStates, previousCodes
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, db.Drop(ctx))
		require.NoError(t, client.Disconnect(ctx))
	})
	keys := []string{"JWT_SECRET", "ENCRYPTION_KEY", "INVITE_CODE", "REGENERATE_INVITE_AFTER_SIGNUP", "BASE_URL", "FRONTEND_URL", "AUTH", "RATE_LIMIT_RPS", "RATE_LIMIT_BURST"}
	previous := map[string]interface{}{}
	for _, key := range keys {
		previous[key] = viper.Get(key)
	}
	t.Cleanup(func() {
		for _, key := range keys {
			viper.Set(key, previous[key])
		}
	})
	viper.Set("JWT_SECRET", "security-audit-router-fixture-signing-key")
	viper.Set("ENCRYPTION_KEY", "security-audit-router-fixture-encryption-key")
	viper.Set("FRONTEND_URL", "http://localhost:3001")
	viper.Set("BASE_URL", "http://localhost:3000")
	viper.Set("AUTH.BUILTIN.ENABLED", true)
	viper.Set("AUTH.BUILTIN.SIGNUP_ENABLED", true)
	viper.Set("RATE_LIMIT_RPS", 10000)
	viper.Set("RATE_LIMIT_BURST", 10000)
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("config.yaml", []byte("{}\n"), 0600))
	var logs bytes.Buffer
	oldOutput := logrus.StandardLogger().Out
	logrus.SetOutput(&logs)
	t.Cleanup(func() { logrus.SetOutput(oldOutput) })
	gin.SetMode(gin.TestMode)
	router := SetupRouter()
	requestCount := 0
	invoke := func(method, path, body, token string) *httptest.ResponseRecorder {
		requestCount++
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.RemoteAddr = "192.0.2.211:" + strconv.Itoa(12000+requestCount)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	register := invoke("POST", "/v1/api/auth/register", `{"email":"private-security@example.test","password":"PRIVATE_SECURITY_PASSWORD","name":"PRIVATE_SECURITY_NAME"}`, "")
	require.Equal(t, 201, register.Code)
	var session struct {
		Token string `json:"token"`
		User  struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(register.Body.Bytes(), &session))
	actor, err := primitive.ObjectIDFromHex(session.User.ID)
	require.NoError(t, err)
	require.NotEmpty(t, session.Token)
	for _, email := range []string{"private-security@example.test", "private-unknown@example.test"} {
		require.Equal(t, 401, invoke("POST", "/v1/api/auth/login", `{"email":"`+email+`","password":"PRIVATE_WRONG_PASSWORD"}`, "").Code)
	}
	require.Equal(t, 200, invoke("POST", "/v1/api/auth/login", `{"email":"private-security@example.test","password":"PRIVATE_SECURITY_PASSWORD"}`, "").Code)
	require.Equal(t, 200, invoke("GET", "/v1/api/profile", "", session.Token).Code)
	require.Equal(t, 200, invoke("PUT", "/v1/api/profile", `{"name":"PRIVATE_SECURITY_UPDATED"}`, session.Token).Code)
	require.Equal(t, 400, invoke("PUT", "/v1/api/profile/password", `{"currentPassword":"PRIVATE_WRONG_PASSWORD","newPassword":"PRIVATE_SECURITY_NEW_PASSWORD"}`, session.Token).Code)
	require.Equal(t, 200, invoke("PUT", "/v1/api/profile/password", `{"currentPassword":"PRIVATE_SECURITY_PASSWORD","newPassword":"PRIVATE_SECURITY_NEW_PASSWORD"}`, session.Token).Code)
	require.Equal(t, 200, invoke("POST", "/v1/api/auth/login", `{"email":"private-security@example.test","password":"PRIVATE_SECURITY_NEW_PASSWORD"}`, "").Code)
	require.Equal(t, 200, invoke("POST", "/v1/api/auth/refresh", "", session.Token).Code)
	require.Equal(t, 401, invoke("POST", "/v1/api/auth/refresh", "", "not-a-session").Code)
	require.Equal(t, 200, invoke("GET", "/v1/api/settings/invite-code", "", session.Token).Code)
	require.Equal(t, 200, invoke("POST", "/v1/api/settings/generate-invite-code", "", session.Token).Code)
	require.Equal(t, 200, invoke("GET", "/v1/api/settings/regenerate-setting", "", session.Token).Code)
	require.Equal(t, 200, invoke("PUT", "/v1/api/settings/regenerate-setting", `{"regenerateAfterSignup":false}`, session.Token).Code)
	before, err := os.ReadFile("config.yaml")
	require.NoError(t, err)
	_, err = database.UserColl.UpdateOne(t.Context(), bson.M{"_id": actor}, bson.M{"$set": bson.M{"role": models.RoleUser}})
	require.NoError(t, err)
	for _, action := range []struct{ method, path, body string }{
		{"GET", "/v1/api/settings/invite-code", ""}, {"POST", "/v1/api/settings/generate-invite-code", ""},
		{"GET", "/v1/api/settings/regenerate-setting", ""}, {"PUT", "/v1/api/settings/regenerate-setting", `{"regenerateAfterSignup":true}`},
	} {
		require.Equal(t, 403, invoke(action.method, action.path, action.body, session.Token).Code)
	}
	require.Equal(t, 403, invoke("GET", "/v1/api/platform/security-events", "", session.Token).Code)
	after, err := os.ReadFile("config.yaml")
	require.NoError(t, err)
	require.True(t, bytes.Equal(before, after))
	require.Equal(t, 200, invoke("GET", "/v1/api/account/security-events", "", session.Token).Code)
	_, err = database.UserColl.UpdateOne(t.Context(), bson.M{"_id": actor}, bson.M{"$set": bson.M{"role": models.RoleAdmin}})
	require.NoError(t, err)
	require.Equal(t, 200, invoke("GET", "/v1/api/platform/security-events", "", session.Token).Code)

	providerCalls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerCalls++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"PRIVATE_PROVIDER_ACCESS","token_type":"Bearer","expires_in":3600}`))
			return
		}
		if r.URL.Path == "/userinfo" {
			_, _ = w.Write([]byte(`{"email":"private-security@example.test","name":"PRIVATE_PROVIDER_NAME","sub":"PRIVATE_PROVIDER_SUBJECT"}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer provider.Close()
	viper.Set("AUTH.PROVIDERS", []map[string]interface{}{{"NAME": "fixture", "TYPE": "oauth2", "ENABLED": true, "CLIENT_ID": "PRIVATE_CLIENT_ID", "CLIENT_SECRET": "PRIVATE_CLIENT_SECRET", "AUTHORIZATION_URL": provider.URL + "/authorize", "TOKEN_URL": provider.URL + "/token", "USERINFO_URL": provider.URL + "/userinfo"}})
	authorize := func() string {
		response := invoke("GET", "/v1/api/auth/oauth/fixture/authorize", "", "")
		require.Equal(t, 307, response.Code)
		location, parseErr := url.Parse(response.Header().Get("Location"))
		require.NoError(t, parseErr)
		state := location.Query().Get("state")
		require.NotEmpty(t, state)
		return state
	}
	state := authorize()
	denied := invoke("GET", "/v1/api/auth/oauth/fixture/callback?state="+url.QueryEscape(state)+"&error=PRIVATE_PROVIDER_DENIED&error_description=PRIVATE_PROVIDER_ERROR", "", "")
	require.Equal(t, 307, denied.Code)
	require.Zero(t, providerCalls)
	state = authorize()
	wrongProvider := invoke("GET", "/v1/api/auth/oauth/other/callback?state="+url.QueryEscape(state)+"&code=PRIVATE_WRONG_PROVIDER_CODE", "", "")
	require.Equal(t, 307, wrongProvider.Code)
	require.Zero(t, providerCalls)
	state = authorize()
	callback := invoke("GET", "/v1/api/auth/oauth/fixture/callback?state="+url.QueryEscape(state)+"&code=PRIVATE_PROVIDER_CODE", "", "")
	require.Equal(t, 307, callback.Code)
	require.Equal(t, 2, providerCalls)
	location, err := url.Parse(callback.Header().Get("Location"))
	require.NoError(t, err)
	code := location.Query().Get("code")
	require.NotEmpty(t, code)
	require.Equal(t, 200, invoke("POST", "/v1/api/auth/oauth/exchange", `{"code":"`+code+`"}`, "").Code)
	require.Equal(t, 401, invoke("POST", "/v1/api/auth/oauth/exchange", `{"code":"`+code+`"}`, "").Code)
	// Current account deletion blocks both a signed old session and data release.
	_, err = database.UserColl.UpdateOne(t.Context(), bson.M{"_id": actor}, bson.M{"$set": bson.M{"deleted_at": time.Now()}})
	require.NoError(t, err)
	require.Equal(t, 401, invoke("GET", "/v1/api/account/security-events", "", session.Token).Code)
	rows, err := db.Collection("security_audit_events").Find(t.Context(), bson.M{})
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close(t.Context())) }()
	var events []models.SecurityAuditEvent
	require.NoError(t, rows.All(t.Context(), &events))
	operations := map[primitive.ObjectID][]models.SecurityAuditEvent{}
	actions := map[string]bool{}
	for _, event := range events {
		require.True(t, services.ValidSecurityAuditEvent(event))
		operations[event.OperationID] = append(operations[event.OperationID], event)
		actions[event.Action] = true
		if event.Action == "account.password_login" && event.Outcome == "failed" {
			require.Equal(t, "anonymous", event.ActorType)
			require.True(t, event.ActorID.IsZero())
		}
	}
	for _, pair := range operations {
		require.Len(t, pair, 2)
		require.Equal(t, pair[0].RequestID, pair[1].RequestID)
	}
	for _, action := range []string{"account.registered", "account.password_login", "account.token_refreshed", "account.profile_read", "account.profile_updated", "account.password_changed", "platform.invite_read", "platform.invite_rotated", "platform.invite_policy_read", "platform.invite_policy_updated", "account.oauth_authorized", "account.oauth_callback", "account.oauth_exchanged", "account.security_events_read", "platform.security_events_read"} {
		require.True(t, actions[action], action)
	}
	encoded, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "PRIVATE_")
	require.NotContains(t, string(encoded), "@example.test")
	require.NotContains(t, string(encoded), "workspaceId")
	require.NotContains(t, logs.String(), "PRIVATE_")
	require.NotContains(t, logs.String(), "@example.test")
	require.NotContains(t, logs.String(), viper.GetString("INVITE_CODE"))
}
