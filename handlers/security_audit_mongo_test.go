package handlers

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/middleware"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestSecurityAuditMongoWriteFailureBeforeAndAfterRealAccountMutation(t *testing.T) {
	uri := os.Getenv("SECURITY_AUDIT_TEST_MONGO_URI")
	if uri == "" {
		uri = os.Getenv("SCOPE_TEST_MONGO_URI")
	}
	if uri == "" {
		t.Skip("set SECURITY_AUDIT_TEST_MONGO_URI to disposable MongoDB")
	}
	client, err := mongo.Connect(t.Context(), options.Client().ApplyURI(uri))
	require.NoError(t, err)
	db := client.Database("security_audit_fault_" + primitive.NewObjectID().Hex())
	previousUsers, previousJWT := database.UserColl, viper.Get("JWT_SECRET")
	database.UserColl = db.Collection("users")
	viper.Set("JWT_SECRET", "security-audit-mongo-fault-fixture-key")
	t.Cleanup(func() {
		database.UserColl = previousUsers
		viper.Set("JWT_SECRET", previousJWT)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, db.Drop(ctx))
		require.NoError(t, client.Disconnect(ctx))
	})
	actor := primitive.NewObjectID()
	_, err = database.UserColl.InsertOne(t.Context(), models.User{ID: actor, Role: models.RoleUser, Name: "Original"})
	require.NoError(t, err)
	// Fault comes from Mongo's actual validation write error, not a fake recorder.
	require.NoError(t, db.CreateCollection(t.Context(), "security_audit_events", options.CreateCollection().SetValidator(bson.M{"phase": bson.M{"$ne": "attempted"}})))
	service := services.NewSecurityAuditService(repositories.NewSecurityAuditRepository(db))
	router := gin.New()
	router.Use(SecurityAuditMiddleware(service), middleware.AuthMiddleware())
	router.PUT("/v1/api/profile", UpdateProfileHandler)
	token, err := services.GenerateJWTToken(actor, "private-fault@example.test", models.RoleUser)
	require.NoError(t, err)
	invoke := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest("PUT", "/v1/api/profile", strings.NewReader(`{"name":"PRIVATE_ACCOUNT_MUTATION"}`))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	blocked := invoke()
	require.Equal(t, 503, blocked.Code)
	require.Contains(t, blocked.Body.String(), "security_audit_unavailable")
	var account models.User
	require.NoError(t, database.UserColl.FindOne(t.Context(), bson.M{"_id": actor}).Decode(&account))
	require.Equal(t, "Original", account.Name)
	require.NoError(t, db.RunCommand(t.Context(), bson.D{{Key: "collMod", Value: "security_audit_events"}, {Key: "validator", Value: bson.M{"phase": "attempted"}}}).Err())
	ambiguous := invoke()
	require.Equal(t, 503, ambiguous.Code)
	require.Contains(t, ambiguous.Body.String(), "security_audit_completion_unavailable")
	require.NotContains(t, ambiguous.Body.String(), "PRIVATE_ACCOUNT_MUTATION")
	require.NotContains(t, ambiguous.Body.String(), "private-fault@example.test")
	require.NoError(t, database.UserColl.FindOne(t.Context(), bson.M{"_id": actor}).Decode(&account))
	require.Equal(t, "PRIVATE_ACCOUNT_MUTATION", account.Name)
	count, err := db.Collection("security_audit_events").CountDocuments(t.Context(), bson.M{"phase": "attempted"})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	count, err = db.Collection("security_audit_events").CountDocuments(t.Context(), bson.M{"phase": "completed"})
	require.NoError(t, err)
	require.Zero(t, count)
}
