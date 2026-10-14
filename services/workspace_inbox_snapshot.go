package services

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/utils/config"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const inboxSnapshotLifetime = 5 * time.Minute

type inboxSnapshot struct {
	Version     int    `json:"v"`
	Kind        string `json:"k"`
	Binding     string `json:"b"`
	Population  string `json:"p"`
	Cutoff      int64  `json:"c"`
	Expires     int64  `json:"x"`
	Environment string `json:"e,omitempty"`
	Namespace   string `json:"n,omitempty"`
	Limit       int    `json:"l"`
	AfterTime   int64  `json:"t,omitempty"`
	AfterID     string `json:"i,omitempty"`
}

func inboxTokenKey() ([]byte, error) {
	secret := config.GetJWTSecret()
	if secret == "" {
		return nil, models.ErrWorkspaceInboxUnavailable
	}
	derive := hmac.New(sha256.New, []byte(secret))
	_, _ = derive.Write([]byte("KubeOrch:workspace-inbox:snapshot:v1"))
	return derive.Sum(nil), nil
}

func encodeInboxSnapshot(claim inboxSnapshot) (string, error) {
	key, err := inboxTokenKey()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(claim)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	token := base64.RawURLEncoding.EncodeToString(data) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(token) > 1024 {
		return "", models.ErrWorkspaceInboxUnavailable
	}
	return token, nil
}

func decodeInboxSnapshot(token, kind string, now time.Time) (inboxSnapshot, error) {
	var claim inboxSnapshot
	if len(token) == 0 || len(token) > 1024 {
		return claim, ErrWorkspaceInboxInvalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return claim, ErrWorkspaceInboxInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || base64.RawURLEncoding.EncodeToString(data) != parts[0] {
		return claim, ErrWorkspaceInboxInvalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(signature) != sha256.Size || base64.RawURLEncoding.EncodeToString(signature) != parts[1] {
		return claim, ErrWorkspaceInboxInvalid
	}
	key, err := inboxTokenKey()
	if err != nil {
		return claim, err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return claim, ErrWorkspaceInboxInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&claim) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return claim, ErrWorkspaceInboxInvalid
	}
	canonical, _ := json.Marshal(claim)
	if !bytes.Equal(canonical, data) || claim.Version != 1 || claim.Kind != kind || !validInboxHash(claim.Binding) || !validInboxHash(claim.Population) || claim.Cutoff <= 0 || claim.Cutoff > 253402300499999 || claim.Expires != claim.Cutoff+inboxSnapshotLifetime.Milliseconds() {
		return claim, ErrWorkspaceInboxInvalid
	}
	selection, err := claim.selection()
	if err != nil || !inboxSelectionValid(selection) {
		return claim, ErrWorkspaceInboxInvalid
	}
	if kind == "all" && (claim.AfterTime != 0 || claim.AfterID != "") {
		return claim, ErrWorkspaceInboxInvalid
	}
	if kind == "page" {
		id, err := primitive.ObjectIDFromHex(claim.AfterID)
		if err != nil || id.IsZero() || id.Hex() != claim.AfterID || claim.AfterTime <= 0 || claim.AfterTime > claim.Cutoff {
			return claim, ErrWorkspaceInboxInvalid
		}
	}
	if now.UnixMilli() < claim.Cutoff || now.UnixMilli() >= claim.Expires {
		return claim, models.ErrWorkspaceInboxConflict
	}
	return claim, nil
}

func (claim inboxSnapshot) selection() (WorkspaceInboxSelection, error) {
	selection := WorkspaceInboxSelection{Namespace: claim.Namespace, Limit: claim.Limit}
	if claim.Environment != "" {
		id, err := primitive.ObjectIDFromHex(claim.Environment)
		if err != nil || id.IsZero() || id.Hex() != claim.Environment {
			return selection, ErrWorkspaceInboxInvalid
		}
		selection.EnvironmentID = id
	}
	return selection, nil
}

func inboxSnapshotBinding(access AlertAccess, membership models.Membership, state models.WorkspaceInboxState, selection WorkspaceInboxSelection) string {
	return importHash(struct {
		Workspace, User, Membership, Role string
		ScopeRevision, StateRevision      int64
		Scope                             *models.ResourceAccessScope
		Environment, Namespace            string
		Limit                             int
	}{access.WorkspaceID().Hex(), access.UserID().Hex(), membership.ID.Hex(), string(membership.Role), membership.AccessScopeRevision, state.Revision, membership.AccessScope, selection.EnvironmentID.Hex(), selection.Namespace, selection.Limit})
}

func inboxPopulation(items []models.WorkspaceInboxItem) string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID.Hex())
	}
	sort.Strings(ids)
	return importHash(ids)
}

func (s *WorkspaceInboxService) Snapshot(ctx context.Context, access AlertAccess, selection WorkspaceInboxSelection) (response models.WorkspaceInboxResponse, err error) {
	ctx, cancel := context.WithTimeout(ctx, WorkspaceInboxOperationTimeout)
	defer cancel()
	if !inboxSelectionValid(selection) {
		return response, ErrWorkspaceInboxInvalid
	}
	membership, err := s.authorize(ctx, access)
	if err != nil {
		return response, err
	}
	state, err := s.State.GetState(ctx, access.WorkspaceID(), access.UserID())
	if err != nil {
		return response, err
	}
	now, err := s.State.ServerTime(ctx)
	if err != nil {
		return response, err
	}
	binding := inboxSnapshotBinding(access, membership, state, selection)
	claim := inboxSnapshot{Version: 1, Kind: "all", Binding: binding, Cutoff: now.UnixMilli(), Expires: now.Add(inboxSnapshotLifetime).UnixMilli(), Namespace: selection.Namespace, Limit: selection.Limit}
	if !selection.EnvironmentID.IsZero() {
		claim.Environment = selection.EnvironmentID.Hex()
	}
	if selection.Cursor != "" {
		claim, err = decodeInboxSnapshot(selection.Cursor, "page", now)
		if err != nil {
			return response, err
		}
		if claim.Binding != binding {
			return response, ErrWorkspaceInboxInvalid
		}
	}
	items, err := s.eligibleItems(ctx, access, state, time.UnixMilli(claim.Cutoff), selection)
	if err != nil {
		return response, inboxProjectionError(err)
	}
	population := inboxPopulation(items)
	if selection.Cursor != "" && population != claim.Population {
		return response, models.ErrWorkspaceInboxConflict
	}
	claim.Population = population
	response = models.WorkspaceInboxResponse{WorkspaceID: access.WorkspaceID(), RecipientID: access.UserID(), StateRevision: state.Revision, Items: []models.WorkspaceInboxItem{}, Total: len(items)}
	for _, item := range items {
		if !item.Read {
			response.UnreadCount++
		}
	}
	start := 0
	if selection.Cursor != "" {
		found := false
		for index, item := range items {
			if item.ID.Hex() == claim.AfterID && item.CreatedAt.UnixMilli() == claim.AfterTime {
				start, found = index+1, true
				break
			}
		}
		if !found {
			return models.WorkspaceInboxResponse{}, models.ErrWorkspaceInboxConflict
		}
	}
	end := min(start+selection.Limit, len(items))
	response.Items = items[start:end]
	if end < len(items) {
		last := items[end-1]
		page := claim
		page.Kind, page.AfterTime, page.AfterID = "page", last.CreatedAt.UnixMilli(), last.ID.Hex()
		next, err := encodeInboxSnapshot(page)
		if err != nil {
			return models.WorkspaceInboxResponse{}, err
		}
		response.PageInfo = models.PageInfo{HasMore: true, NextCursor: &next}
	}
	claim.Kind, claim.AfterTime, claim.AfterID = "all", 0, ""
	response.MarkAllToken, err = encodeInboxSnapshot(claim)
	if err != nil {
		return models.WorkspaceInboxResponse{}, err
	}
	if err = s.currentRead(ctx, access, state); err != nil {
		return models.WorkspaceInboxResponse{}, err
	}
	return response, nil
}

// MarkAllIDs is called under the durable personal-mutation membership lease.
// Its exact population check rejects unseen pre-cutoff inserts and never turns a
// time cutoff alone into permission to mark an event the snapshot did not show.
func (s *WorkspaceInboxService) MarkAllIDs(ctx context.Context, access AlertAccess, state models.WorkspaceInboxState, token string) ([]primitive.ObjectID, error) {
	membership, err := s.authorize(ctx, access)
	if err != nil {
		return nil, err
	}
	now, err := s.State.ServerTime(ctx)
	if err != nil {
		return nil, err
	}
	claim, err := decodeInboxSnapshot(token, "all", now)
	if err != nil {
		return nil, err
	}
	selection, err := claim.selection()
	if err != nil {
		return nil, err
	}
	if claim.Binding != inboxSnapshotBinding(access, membership, state, selection) {
		return nil, models.ErrWorkspaceInboxConflict
	}
	items, err := s.eligibleItems(ctx, access, state, time.UnixMilli(claim.Cutoff), selection)
	if err != nil {
		return nil, inboxProjectionError(err)
	}
	if inboxPopulation(items) != claim.Population {
		return nil, models.ErrWorkspaceInboxConflict
	}
	ids := make([]primitive.ObjectID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	if err := s.currentRead(ctx, access, state); err != nil {
		return nil, err
	}
	return ids, nil
}
