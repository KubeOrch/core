package models

import "go.mongodb.org/mongo-driver/bson/primitive"

// BuildCredentialReference selects a stored credential at an exact revision.
// Raw secret fields and generic secret mounting are deliberately absent.
type BuildCredentialReference struct {
	Kind     string `bson:"kind" json:"kind"`
	ID       string `bson:"id" json:"id"`
	Revision int64  `bson:"revision" json:"revision"`
}

func (r BuildCredentialReference) RegistryID() (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(r.ID)
	return id, err == nil && !id.IsZero() && r.Kind == "registry" && r.Revision > 0
}
