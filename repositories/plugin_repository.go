package repositories

import (
	"context"
	"fmt"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/sirupsen/logrus"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type PluginRepository struct {
	pluginCollection *mongo.Collection
	logger           *logrus.Logger
}

func NewPluginRepository() *PluginRepository {
	db := database.GetDB()
	repo := &PluginRepository{
		pluginCollection: db.Collection("plugins"),
		logger:           logrus.New(),
	}

	// Initialize indexes
	repo.initializeIndexes()

	// Seed built-in plugins
	repo.seedBuiltInPlugins()

	return repo
}

func (r *PluginRepository) initializeIndexes() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Unique index on plugin name
	_, err := r.pluginCollection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.M{"name": 1},
		Options: options.Index().SetUnique(true).SetName("unique_plugin_name"),
	})
	if err != nil {
		r.logger.WithError(err).Warn("Failed to create unique index on plugin name")
	}

}

func (r *PluginRepository) seedBuiltInPlugins() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, plugin := range models.BuiltInPlugins {
		plugin.CreatedAt = time.Now()
		plugin.UpdatedAt = time.Now()

		// ReplaceOne: completely replace existing document to ensure all fields are updated
		filter := bson.M{"_id": plugin.ID}
		opts := options.Replace().SetUpsert(true)

		_, err := r.pluginCollection.ReplaceOne(ctx, filter, plugin, opts)
		if err != nil {
			r.logger.WithError(err).WithField("plugin", plugin.ID).Warn("Failed to seed plugin")
		}
	}

	r.logger.WithField("count", len(models.BuiltInPlugins)).Info("Seeded built-in plugins")
}

// ListAll returns all available plugins
func (r *PluginRepository) ListAll(ctx context.Context) ([]models.Plugin, error) {
	cursor, err := r.pluginCollection.Find(ctx, bson.M{},
		options.Find().SetSort(bson.D{{Key: "display_name", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to list plugins: %w", err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var plugins []models.Plugin
	if err := cursor.All(ctx, &plugins); err != nil {
		return nil, fmt.Errorf("failed to decode plugins: %w", err)
	}
	for i := range plugins {
		plugins[i].Support = plugins[i].Support.Normalized()
	}

	return plugins, nil
}

// GetByID returns a plugin by its ID
func (r *PluginRepository) GetByID(ctx context.Context, id string) (*models.Plugin, error) {
	var plugin models.Plugin
	err := r.pluginCollection.FindOne(ctx, bson.M{"_id": id}).Decode(&plugin)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, fmt.Errorf("plugin not found")
		}
		return nil, fmt.Errorf("failed to get plugin: %w", err)
	}
	plugin.Support = plugin.Support.Normalized()
	return &plugin, nil
}
