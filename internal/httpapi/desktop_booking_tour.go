// The presentation adapter accepts only fixed actions in the isolated desktop demo.
// Credentials for the three sample identities stay in the launcher.
package httpapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

type bookingTourHandlers struct {
	*deps
	client *http.Client
}

func newBookingTourHandlers(d *deps, socket string) *bookingTourHandlers {
	return &bookingTourHandlers{d, &http.Client{Timeout: 22 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
	}}}
}

func (h *bookingTourHandlers) serve(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	user, ok := h.requestUser(c.Request, false)
	if !ok || user.LoginName != "demo-director" {
		c.AbortWithStatus(403)
		return
	}
	account, found := h.repo.UserByLoginName(user.LoginName)
	if !found || account.ID != user.ID || account.PlatformRole != "enterprise_reader" {
		c.AbortWithStatus(403)
		return
	}
	action := "state"
	if c.Request.Method == http.MethodPost {
		if c.GetHeader("Origin") != "https://"+c.Request.Host || c.GetHeader("X-Booking-Demo") != "1" {
			c.AbortWithStatus(403)
			return
		}
		action = c.Param("action")
		switch action {
		case "handoff", "revoke", "running", "enqueue", "cancel", "reopen", "verify", "reset":
		default:
			c.AbortWithStatus(404)
			return
		}
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, "http://sample/"+action, nil)
	if err != nil {
		c.AbortWithStatus(400)
		return
	}
	res, err := h.client.Do(req)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	defer res.Body.Close()
	c.Header("Content-Type", "application/json")
	c.Status(res.StatusCode)
	_, _ = io.Copy(c.Writer, io.LimitReader(res.Body, 64<<10))
}
