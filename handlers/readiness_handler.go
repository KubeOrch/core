package handlers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

const readinessTimeout = 500 * time.Millisecond

// NewReadinessHandler reports bounded database and startup dependency readiness.
// It exposes no database identity, settings, index details or customer health.
func NewReadinessHandler(db *mongo.Database, gates ...func() bool) gin.HandlerFunc {
	return newReadinessHandler(func(ctx context.Context) error {
		if db == nil {
			return errors.New("database unavailable")
		}
		return db.Client().Ping(ctx, readpref.Primary())
	}, gates...)
}

func newReadinessHandler(ping func(context.Context) error, gates ...func() bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		unavailable := func() { c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"}) }
		if ping == nil || len(gates) > 8 {
			unavailable()
			return
		}
		ready := func() bool {
			for _, gate := range gates {
				if gate == nil || !gate() {
					return false
				}
			}
			return true
		}
		if !ready() {
			unavailable()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
		defer cancel()
		if ping(ctx) != nil || ctx.Err() != nil || !ready() {
			unavailable()
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	}
}
