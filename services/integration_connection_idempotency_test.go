package services

import (
	"context"
	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestIntegrationCreateReplayAndConflict(t *testing.T) {
	s := NewIntegrationConnectionService(repositories.NewIntegrationConnectionMemoryStore(), testCipher{"x"})
	w, a := primitive.NewObjectID(), primitive.NewObjectID()
	req := models.CreateIntegrationConnectionRequest{Provider: "demo", Name: "x"}
	one, e := s.Create(context.Background(), w, a, "k", req)
	if e != nil {
		t.Fatal(e)
	}
	two, e := s.Create(context.Background(), w, a, "k", req)
	if e != nil || one.ID != two.ID {
		t.Fatalf("replay failed %v", e)
	}
	req.Name = "changed"
	if _, e = s.Create(context.Background(), w, a, "k", req); e == nil {
		t.Fatal("expected conflict")
	}
}
