package services

import (
	"context"
	"errors"
	"time"

	"github.com/KubeOrch/core/database"
	"github.com/KubeOrch/core/models"
	"github.com/sirupsen/logrus"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// CreateWorkflow creates a new workflow
func CreateWorkflow(workflow *models.Workflow) error {
	if !workflow.WorkspaceID.IsZero() {
		return errors.New("scoped workflow requires workspace service")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Set timestamps
	now := time.Now()
	workflow.CreatedAt = now
	workflow.UpdatedAt = now
	workflow.CurrentVersion = 1
	workflow.Status = models.WorkflowStatusDraft
	workflow.RunCount = 0
	workflow.SuccessCount = 0
	workflow.FailureCount = 0

	// Initialize empty nodes and edges if not provided
	if workflow.Nodes == nil {
		workflow.Nodes = []models.WorkflowNode{}
	}
	if workflow.Edges == nil {
		workflow.Edges = []models.WorkflowEdge{}
	}
	if workflow.Versions == nil {
		workflow.Versions = []models.WorkflowVersion{}
	}
	if workflow.Tags == nil {
		workflow.Tags = []string{}
	}

	// Create initial version
	initialVersion := models.WorkflowVersion{
		Version:     1,
		Nodes:       workflow.Nodes,
		Edges:       workflow.Edges,
		Description: "Initial version",
		CreatedAt:   now,
		CreatedBy:   workflow.OwnerID,
	}
	workflow.Versions = append(workflow.Versions, initialVersion)

	result, err := database.WorkflowColl.InsertOne(ctx, workflow)
	if err != nil {
		return err
	}

	workflow.ID = result.InsertedID.(primitive.ObjectID)
	return nil
}

// GetWorkflowByID retrieves a workflow by its ID
func GetWorkflowByID(id primitive.ObjectID) (*models.Workflow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var workflow models.Workflow
	filter := bson.M{"_id": id, "deleted_at": nil}

	err := database.WorkflowColl.FindOne(ctx, LegacyWorkflowFilter(filter)).Decode(&workflow)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, errors.New("workflow not found")
		}
		return nil, err
	}

	return &workflow, nil
}

// UpdateWorkflow updates a workflow
func UpdateWorkflow(id primitive.ObjectID, updates bson.M) (*models.Workflow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Add updated timestamp
	updates["updated_at"] = time.Now()

	filter := bson.M{"_id": id, "deleted_at": nil}
	update := bson.M{"$set": updates}

	var workflow models.Workflow
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	err := database.WorkflowColl.FindOneAndUpdate(ctx, LegacyWorkflowFilter(filter), update, opts).Decode(&workflow)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, errors.New("workflow not found")
		}
		return nil, err
	}

	return &workflow, nil
}

// SaveWorkflowVersion saves the current state as a new version
// This now uses the new separate collection for versions
func SaveWorkflowVersion(id primitive.ObjectID, nodes []models.WorkflowNode, edges []models.WorkflowEdge, description string, userID primitive.ObjectID) (*models.WorkflowVersionDoc, error) {
	input := CreateVersionInput{
		WorkflowID:  id,
		Nodes:       nodes,
		Edges:       edges,
		Description: description,
		UserID:      userID,
		IsAutomatic: true, // Called from RunWorkflow, so it's automatic
	}

	return CreateVersion(input)
}

// ListWorkflows lists all workflows for a user
func ListWorkflows(ownerID primitive.ObjectID) ([]models.Workflow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{
		"owner_id":   ownerID,
		"deleted_at": nil,
	}

	cursor, err := database.WorkflowColl.Find(ctx, LegacyWorkflowFilter(filter), options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := cursor.Close(ctx); err != nil {
			logrus.WithError(err).Warn("Failed to close cursor")
		}
	}()

	var workflows []models.Workflow
	if err = cursor.All(ctx, &workflows); err != nil {
		return nil, err
	}

	return workflows, nil
}

// DeleteWorkflow soft deletes a workflow
func DeleteWorkflow(id primitive.ObjectID) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	now := time.Now()
	filter := bson.M{"_id": id}
	update := bson.M{
		"$set": bson.M{
			"deleted_at": now,
			"updated_at": now,
		},
	}

	result, err := database.WorkflowColl.UpdateOne(ctx, LegacyWorkflowFilter(filter), update)
	if err != nil {
		return err
	}

	if result.MatchedCount == 0 {
		return errors.New("workflow not found")
	}

	return nil
}

// CloneWorkflow creates a copy of an existing workflow
func CloneWorkflow(id primitive.ObjectID, newName string, ownerID primitive.ObjectID) (*models.Workflow, error) {
	// Get original workflow
	original, err := GetWorkflowByID(id)
	if err != nil {
		return nil, err
	}

	if original.OwnerID != ownerID {
		return nil, errors.New("workflow not found")
	}

	// Create new workflow with copied data
	cloned := &models.Workflow{
		Name:        newName,
		Description: original.Description + " (Cloned)",
		Status:      models.WorkflowStatusDraft,
		Tags:        original.Tags,
		Nodes:       original.Nodes,
		Edges:       original.Edges,
		OwnerID:     ownerID,
		ClusterID:   original.ClusterID,
		TeamID:      original.TeamID,
	}

	err = CreateWorkflow(cloned)
	if err != nil {
		return nil, err
	}

	return cloned, nil
}

// UpdateWorkflowStatus updates the status of a workflow
func UpdateWorkflowStatus(id primitive.ObjectID, status models.WorkflowStatus) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{"_id": id}
	update := bson.M{
		"$set": bson.M{
			"status":     status,
			"updated_at": time.Now(),
		},
	}

	result, err := database.WorkflowColl.UpdateOne(ctx, LegacyWorkflowFilter(filter), update)
	if err != nil {
		return err
	}

	if result.MatchedCount == 0 {
		return errors.New("workflow not found")
	}

	return nil
}

// RecordWorkflowRun records a workflow execution
func RecordWorkflowRun(run *models.WorkflowRun) error {
	workflow, err := GetWorkflowByID(run.WorkflowID)
	if err != nil {
		return err
	}
	release, leaseErr := AcquireLegacyWorkflowOperation(context.Background(), run.WorkflowID, workflow.OwnerID)
	if leaseErr != nil {
		return leaseErr
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	result, err := database.WorkflowRunColl.InsertOne(ctx, run)
	if err != nil {
		return err
	}

	run.ID = result.InsertedID.(primitive.ObjectID)

	// Update workflow statistics
	updateFilter := bson.M{"_id": run.WorkflowID}
	updateDoc := bson.M{
		"$inc": bson.M{
			"run_count": 1,
		},
		"$set": bson.M{
			"last_run_at": run.StartedAt,
		},
	}

	switch run.Status {
	case "completed":
		updateDoc["$inc"].(bson.M)["success_count"] = 1
	case "failed":
		updateDoc["$inc"].(bson.M)["failure_count"] = 1
	}

	_, err = database.WorkflowColl.UpdateOne(ctx, LegacyWorkflowFilter(updateFilter), updateDoc)
	return err
}

// GetWorkflowRuns gets execution history for a workflow
func GetWorkflowRuns(workflowID primitive.ObjectID, limit int) ([]models.WorkflowRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{"workflow_id": workflowID}
	opts := options.Find().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetLimit(int64(limit))

	cursor, err := database.WorkflowRunColl.Find(ctx, LegacyWorkflowFilter(filter), opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := cursor.Close(ctx); err != nil {
			logrus.WithError(err).Warn("Failed to close cursor")
		}
	}()

	var runs []models.WorkflowRun
	if err = cursor.All(ctx, &runs); err != nil {
		return nil, err
	}

	return runs, nil
}

// GetRecentWorkflows returns the most recently updated workflows for a user,
// excluding heavy fields (nodes, edges, versions) for dashboard use.
func GetRecentWorkflows(ownerID primitive.ObjectID, limit int) ([]models.Workflow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{
		"owner_id":   ownerID,
		"deleted_at": nil,
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: -1}}).
		SetLimit(int64(limit)).
		SetProjection(bson.M{
			"nodes":    0,
			"edges":    0,
			"versions": 0,
		})

	cursor, err := database.WorkflowColl.Find(ctx, LegacyWorkflowFilter(filter), opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := cursor.Close(ctx); err != nil {
			logrus.WithError(err).Warn("Failed to close cursor")
		}
	}()

	var workflows []models.Workflow
	if err = cursor.All(ctx, &workflows); err != nil {
		return nil, err
	}

	return workflows, nil
}

// GetWorkflowsByUserAndCluster gets all workflows for a user that use a specific cluster
func GetWorkflowsByUserAndCluster(ownerID primitive.ObjectID, clusterID string) ([]models.Workflow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{
		"owner_id":   ownerID,
		"cluster_id": clusterID,
	}

	cursor, err := database.WorkflowColl.Find(ctx, LegacyWorkflowFilter(filter))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := cursor.Close(ctx); err != nil {
			logrus.WithError(err).Warn("Failed to close cursor")
		}
	}()

	var workflows []models.Workflow
	if err = cursor.All(ctx, &workflows); err != nil {
		return nil, err
	}

	return workflows, nil
}

// UpdateWorkflowDeploymentImage updates the image field of all deployment nodes in a workflow
// This is called after a build completes to set the built image reference
func UpdateWorkflowDeploymentImage(workflowID primitive.ObjectID, imageRef string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Get the workflow
	workflow, err := GetWorkflowByID(workflowID)
	if err != nil {
		return err
	}

	// Update deployment nodes with the built image
	updated := false
	for i := range workflow.Nodes {
		if workflow.Nodes[i].Type == "deployment" {
			if workflow.Nodes[i].Data == nil {
				workflow.Nodes[i].Data = make(map[string]interface{})
			}
			workflow.Nodes[i].Data["image"] = imageRef
			updated = true
		}
	}

	if !updated {
		// No deployment nodes to update
		return nil
	}

	// Save the updated nodes
	filter := bson.M{"_id": workflowID, "deleted_at": nil}
	update := bson.M{
		"$set": bson.M{
			"nodes":      workflow.Nodes,
			"updated_at": time.Now(),
		},
	}

	result, err := database.WorkflowColl.UpdateOne(ctx, LegacyWorkflowFilter(filter), update)
	if err != nil {
		return err
	}

	if result.MatchedCount == 0 {
		return errors.New("workflow not found")
	}

	logrus.WithFields(logrus.Fields{
		"workflow_id": workflowID.Hex(),
		"image_ref":   imageRef,
	}).Info("Updated workflow deployment image")

	return nil
}
