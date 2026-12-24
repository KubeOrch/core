package repositories_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KubeOrch/core/repositories"
	"github.com/KubeOrch/core/services"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestTerminalMongoCrossInstanceAtomicConsumeExpiryAndOutage(t *testing.T) {
	uri := os.Getenv("TERMINAL_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set TERMINAL_TEST_MONGO_URI to a disposable MongoDB")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	aClient, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = aClient.Disconnect(context.Background()) }()
	bClient, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	require.NoError(t, err)
	defer func() { _ = bClient.Disconnect(context.Background()) }()
	require.NoError(t, aClient.Ping(ctx, nil))
	require.NoError(t, bClient.Ping(ctx, nil))
	name := "kubeorch_terminal_test_" + primitive.NewObjectID().Hex()
	db := aClient.Database(name)
	defer func() { _ = db.Drop(context.Background()) }()
	aRepo, bRepo := repositories.NewTerminalTicketRepository(db), repositories.NewTerminalTicketRepository(bClient.Database(name))
	require.NoError(t, aRepo.EnsureIndexes(ctx))
	a, b := services.NewTerminalTicketService(aRepo), services.NewTerminalTicketService(bRepo)
	user, resource := primitive.NewObjectID(), primitive.NewObjectID()
	ticket, expires, err := a.IssueContext(ctx, user, resource, "exec")
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(2*time.Minute), expires, time.Second)
	var stored bson.M
	require.NoError(t, db.Collection("terminal_tickets").FindOne(ctx, bson.M{"resource_id": resource}).Decode(&stored))
	require.Len(t, stored["_id"].(string), 64)
	require.NotContains(t, stored, "ticket")
	require.NotEqual(t, ticket, stored["_id"])
	for _, invalid := range []func() error{
		func() error {
			return b.Consume(ticket, primitive.NewObjectID(), resource, services.TerminalTicketAudience, "exec")
		},
		func() error {
			return b.Consume(ticket, user, primitive.NewObjectID(), services.TerminalTicketAudience, "exec")
		},
		func() error { return b.Consume(ticket, user, resource, "another-audience", "exec") },
		func() error { return b.Consume(ticket, user, resource, services.TerminalTicketAudience, "logs") },
	} {
		require.ErrorIs(t, invalid(), services.ErrTerminalTicketInvalid)
	}
	var wg sync.WaitGroup
	var winners atomic.Int32
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			svc := a
			if i%2 == 1 {
				svc = b
			}
			id, err := svc.ConsumeForResourceContext(ctx, ticket, resource, services.TerminalTicketAudience, "exec")
			if err == nil && id == user {
				winners.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	require.Equal(t, int32(1), winners.Load())
	_, err = b.ConsumeForResource(ticket, resource, services.TerminalTicketAudience, "exec")
	require.ErrorIs(t, err, services.ErrTerminalTicketInvalid)
	ticket, _, err = a.Issue(user, resource, "exec")
	require.NoError(t, err)
	_, err = db.Collection("terminal_tickets").UpdateMany(ctx, bson.M{"used_at": nil}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Second)}})
	require.NoError(t, err)
	_, err = b.ConsumeForResource(ticket, resource, services.TerminalTicketAudience, "exec")
	require.ErrorIs(t, err, services.ErrTerminalTicketInvalid, "expiry cannot depend on TTL deletion timing")
	ticket, _, err = a.Issue(user, resource, "exec")
	require.NoError(t, err)
	require.NoError(t, bClient.Disconnect(ctx))
	_, err = b.ConsumeForResource(ticket, resource, services.TerminalTicketAudience, "exec")
	require.ErrorIs(t, err, services.ErrTerminalTicketStoreUnavailable)
	credential, _, err := b.Issue(user, resource, "exec")
	require.ErrorIs(t, err, services.ErrTerminalTicketStoreUnavailable)
	require.Empty(t, credential)
	// Failed DB operations did not mint or consume local fallback credentials.
	require.NoError(t, a.Consume(ticket, user, resource, services.TerminalTicketAudience, "exec"))
}
