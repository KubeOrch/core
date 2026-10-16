package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KubeOrch/core/models"
	"github.com/KubeOrch/core/pkg/api"
	"github.com/KubeOrch/core/services"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const securityAuditResolvedActorKey = "securityAuditResolvedActor"
const securityAuditFailedKey = "securityAuditFailed"

// Set only after password/signature/one-time-code verification, never after
// merely finding a submitted email address or parsing an unsigned input.
func securityAuditResolvedAccount(c *gin.Context, id primitive.ObjectID) {
	if !id.IsZero() {
		c.Set(securityAuditResolvedActorKey, id)
	}
}

type securityOperation struct {
	action    string
	protected bool
	refresh   bool
}

func securityAuditOperation(c *gin.Context) (securityOperation, bool) {
	var op securityOperation
	switch c.Request.Method + " " + c.FullPath() {
	case "POST /v1/api/auth/register":
		op.action = "account.registered"
	case "POST /v1/api/auth/login":
		op.action = "account.password_login"
	case "POST /v1/api/auth/refresh":
		op = securityOperation{"account.token_refreshed", true, true}
	case "GET /v1/api/auth/oauth/:provider/authorize":
		op.action = "account.oauth_authorized"
	case "GET /v1/api/auth/oauth/:provider/callback":
		op.action = "account.oauth_callback"
	case "POST /v1/api/auth/oauth/exchange":
		op.action = "account.oauth_exchanged"
	case "GET /v1/api/profile":
		op = securityOperation{"account.profile_read", true, false}
	case "PUT /v1/api/profile":
		op = securityOperation{"account.profile_updated", true, false}
	case "PUT /v1/api/profile/password":
		op = securityOperation{"account.password_changed", true, false}
	case "GET /v1/api/settings/invite-code":
		op = securityOperation{"platform.invite_read", true, false}
	case "POST /v1/api/settings/generate-invite-code":
		op = securityOperation{"platform.invite_rotated", true, false}
	case "GET /v1/api/settings/regenerate-setting":
		op = securityOperation{"platform.invite_policy_read", true, false}
	case "PUT /v1/api/settings/regenerate-setting":
		op = securityOperation{"platform.invite_policy_updated", true, false}
	case "GET /v1/api/account/security-events":
		op = securityOperation{"account.security_events_read", true, false}
	case "GET /v1/api/platform/security-events":
		op = securityOperation{"platform.security_events_read", true, false}
	default:
		return op, false
	}
	return op, true
}

// SecurityAuditMiddleware wraps complete finite operations, including auth
// middleware rejection and OAuth redirects. It never serializes bodies to audit.
func SecurityAuditMiddleware(service *services.SecurityAuditService) gin.HandlerFunc {
	return func(c *gin.Context) {
		op, audited := securityAuditOperation(c)
		if !audited {
			c.Next()
			return
		}
		c.Header("Cache-Control", "no-store")
		actor := primitive.NilObjectID
		var identityErr error
		if op.protected {
			actor, identityErr = currentSecurityIdentity(c, service, op.refresh)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		attempt, err := service.Begin(ctx, op.action, api.RequestID(c), actor)
		cancel()
		if err != nil {
			// Preserve the established auth boundary for a request that carries no
			// credential. The downstream AuthMiddleware will produce its normal 401;
			// a supplied credential still fails closed with 503 before any handler.
			if op.protected && strings.TrimSpace(c.GetHeader("Authorization")) == "" && c.Query("token") == "" {
				c.Next()
				return
			}
			api.AbortProblem(c, 503, "security_audit_unavailable", "Security evidence unavailable", "The action was not started because its security evidence capacity or storage is unavailable.")
			return
		}
		original := c.Writer
		baselineHeaders := original.Header().Clone()
		buffered := &auditResponseWriter{ResponseWriter: original, headers: baselineHeaders.Clone(), status: 200, size: -1, limit: 1 << 20}
		c.Writer = buffered
		defer func() { c.Writer = original }()
		if identityErr != nil {
			status, code, detail := 401, "current_account_required", "An active account and an interactive session are required."
			if !errors.Is(identityErr, services.ErrSecurityAuditUnauthorized) {
				status, code, detail = 503, "security_authority_unavailable", "Current account authority could not be verified."
			}
			api.AbortProblem(c, status, code, "Account authorization unavailable", detail)
		} else {
			if !actor.IsZero() {
				securityAuditResolvedAccount(c, actor)
			}
			func() {
				defer func() {
					if recover() != nil {
						buffered.body.Reset()
						buffered.headers = baselineHeaders.Clone()
						buffered.status, buffered.size = 500, -1
						api.AbortProblem(c, 500, "security_operation_failed", "Security operation failed", "The action could not be completed. Check current state before retrying.")
					}
				}()
				c.Next()
			}()
		}
		c.Writer = original
		failed, _ := c.Get(securityAuditFailedKey)
		succeeded := buffered.status < 400 && !buffered.overflow && failed != true
		reason := "rejected"
		switch {
		case buffered.status >= 500 || buffered.overflow:
			reason = "unavailable"
		case buffered.status == 400:
			reason = "invalid_request"
		case buffered.status == 403:
			reason = "denied"
		}
		if resolved, exists := c.Get(securityAuditResolvedActorKey); exists {
			if id, valid := resolved.(primitive.ObjectID); valid {
				actor = id
			}
		}
		ctx, cancel = context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		err = service.Complete(ctx, attempt, actor, succeeded, reason)
		cancel()
		if err != nil {
			restoreSecurityResponseHeaders(original, baselineHeaders)
			api.AbortProblem(c, 503, "security_audit_completion_unavailable", "Security evidence completion unavailable", "The action may already have completed. Credentials and redirects were withheld. Check current account or settings state before retrying; a consumed OAuth flow must be restarted.")
			return
		}
		if buffered.overflow {
			restoreSecurityResponseHeaders(original, baselineHeaders)
			api.AbortProblem(c, 503, "security_response_unavailable", "Security response unavailable", "The action may have completed, but its response exceeded the supported size. Check current state before retrying.")
			return
		}
		for key := range original.Header() {
			original.Header().Del(key)
		}
		for key, values := range buffered.headers {
			original.Header()[key] = values
		}
		original.WriteHeader(buffered.status)
		_, _ = original.Write(buffered.body.Bytes())
	}
}

func restoreSecurityResponseHeaders(writer gin.ResponseWriter, baseline http.Header) {
	for key := range writer.Header() {
		writer.Header().Del(key)
	}
	for key, values := range baseline {
		writer.Header()[key] = append([]string(nil), values...)
	}
	for _, key := range []string{"Set-Cookie", "Location", "Refresh", "Content-Length"} {
		writer.Header().Del(key)
	}
	writer.Header().Set("Cache-Control", "no-store")
}

func currentSecurityIdentity(c *gin.Context, service *services.SecurityAuditService, refresh bool) (primitive.ObjectID, error) {
	header := c.GetHeader("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || c.Query("token") != "" {
		return primitive.NilObjectID, services.ErrSecurityAuditUnauthorized
	}
	var claims *services.JWTClaims
	var err error
	if refresh {
		claims, err = services.ValidateJWTTokenForRefresh(strings.TrimPrefix(header, "Bearer "))
	} else {
		claims, err = services.ValidateJWTToken(strings.TrimPrefix(header, "Bearer "))
	}
	if err != nil {
		return primitive.NilObjectID, services.ErrSecurityAuditUnauthorized
	}
	id, err := primitive.ObjectIDFromHex(claims.UserID)
	if err != nil || id.IsZero() {
		return primitive.NilObjectID, services.ErrSecurityAuditUnauthorized
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	_, err = service.CurrentUser(ctx, id)
	if err != nil {
		return primitive.NilObjectID, err
	}
	return id, nil
}

func SecurityAuditListHandler(service *services.SecurityAuditService, platform bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		id, err := currentSecurityIdentity(c, service, false)
		if err != nil {
			writeSecurityQueryError(c, err)
			return
		}
		q := models.SecurityAuditQuery{Limit: 20}
		for key, values := range c.Request.URL.Query() {
			if len(values) != 1 || values[0] == "" {
				writeSecurityQueryError(c, services.ErrSecurityAuditQuery)
				return
			}
			switch key {
			case "limit":
				q.Limit, err = strconv.Atoi(values[0])
			case "cursor":
				q.Cursor = values[0]
			case "action":
				q.Action = values[0]
			case "outcome":
				q.Outcome = values[0]
			case "from":
				q.From, err = time.Parse(time.RFC3339, values[0])
			case "to":
				q.To, err = time.Parse(time.RFC3339, values[0])
			default:
				err = services.ErrSecurityAuditQuery
			}
			if err != nil {
				writeSecurityQueryError(c, services.ErrSecurityAuditQuery)
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		response, err := service.List(ctx, id, platform, q)
		if err != nil {
			writeSecurityQueryError(c, err)
			return
		}
		c.JSON(http.StatusOK, response)
	}
}

func writeSecurityQueryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrSecurityAuditQuery):
		api.WriteProblem(c, 400, "invalid_security_event_query", "Invalid security event query", "Use supported filters, a page limit from 1 to 50, and a current cursor for this account and boundary.")
	case errors.Is(err, services.ErrSecurityAuditUnauthorized):
		api.WriteProblem(c, 401, "current_account_required", "Current account required", "An active account and an interactive session are required.")
	case errors.Is(err, services.ErrSecurityAuditForbidden):
		api.WriteProblem(c, 403, "platform_admin_required", "Platform admin required", "Current active platform admin authority is required.")
	default:
		api.WriteProblem(c, 503, "security_audit_unavailable", "Security evidence unavailable", "Security evidence cannot be queried at this time.")
	}
}
