package models

import (
	"context"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type applicationAuthorizationKey struct{}

// ApplicationAuthorizationFence couples the authorized persisted snapshot to
// repository reads and writes. All application writers increment the revision.
type ApplicationAuthorizationFence struct {
	WorkspaceID, ApplicationID, EnvironmentID primitive.ObjectID
	Revision                                  int64
}

func WithApplicationAuthorization(ctx context.Context, application Application) context.Context {
	return context.WithValue(ctx, applicationAuthorizationKey{}, ApplicationAuthorizationFence{WorkspaceID: application.WorkspaceID, ApplicationID: application.ID, EnvironmentID: application.EnvironmentID, Revision: application.AuthorizationRevision})
}
func ApplicationAuthorizationFromContext(ctx context.Context) (ApplicationAuthorizationFence, bool) {
	fence, ok := ctx.Value(applicationAuthorizationKey{}).(ApplicationAuthorizationFence)
	return fence, ok
}
