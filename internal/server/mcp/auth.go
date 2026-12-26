// 职责: 隐藏未启用的 MCP 入口，限制验证开销并为已验证的请求加载有效 Owner。
// 关联文件:
//
//	internal/server/mcp/server.go
//	internal/server/biz/system_mcp.go
//	internal/server/routes.go
//
// 注意事项: 系统权限仅用于查找 Owner，工具沿用用户身份和原有权限策略。
package mcp

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/user"
)

type attempts struct {
	expires time.Time
	count   int
}
type failureLimiter struct {
	mu        sync.Mutex
	nextSweep time.Time
	ips       map[string]*attempts
}

// Reserve before bcrypt so parallel attempts cannot bypass the limit. Refund successes only.
func (l *failureLimiter) reserve(ip string) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.ips == nil {
		l.ips = make(map[string]*attempts)
	}
	if !now.Before(l.nextSweep) {
		for k, v := range l.ips {
			if !now.Before(v.expires) {
				delete(l.ips, k)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	a := l.ips[ip]
	if a == nil || !now.Before(a.expires) {
		if a == nil && len(l.ips) >= 16384 {
			return nil
		}
		a = &attempts{expires: now.Add(time.Minute)}
		l.ips[ip] = a
	}
	if a.count >= 10 {
		return nil
	}
	a.count++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		a.count--
		if a.count == 0 && l.ips[ip] == a {
			delete(l.ips, ip)
		}
	}
}

func (h *Handler) RequireEnabled(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	settings, err := h.System.MCPSettingsView(c.Request.Context())
	if err != nil || !settings.Enabled || !settings.HasToken {
		c.AbortWithStatus(http.StatusNotFound)
	}
}

// Options applies the same blocked-IP and hidden-switch rules before answering preflight.
func (h *Handler) Options(c *gin.Context) {
	settings := h.System.SecuritySettingsOrDefault(c.Request.Context())
	addr, err := netip.ParseAddr(strings.TrimSpace(c.ClientIP()))
	if err == nil {
		for _, raw := range settings.BlockedIPs {
			if prefix, e := netip.ParsePrefix(raw); e == nil && prefix.Contains(addr) {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			if blocked, e := netip.ParseAddr(raw); e == nil && blocked == addr {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
		}
	}
	h.RequireEnabled(c)
	if c.IsAborted() {
		return
	}
	c.Status(http.StatusNoContent)
}

func token(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return r.Header.Get("X-MCP-Token")
	}
	scheme, value, ok := strings.Cut(auth, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

func (h *Handler) authenticate(c *gin.Context) bool {
	refund := h.failures.reserve(c.ClientIP())
	if refund == nil {
		c.Header("Retry-After", "60")
		c.AbortWithStatus(http.StatusTooManyRequests)
		return false
	}
	raw := token(c.Request)
	if raw == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return false
	}
	select {
	case h.checks <- struct{}{}:
		defer func() { <-h.checks }()
	default:
		refund()
		c.Header("Retry-After", "1")
		c.AbortWithStatus(http.StatusTooManyRequests)
		return false
	}
	ok, err := h.System.VerifyMCPToken(c.Request.Context(), raw)
	if err != nil {
		refund()
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return false
	}
	if !ok {
		c.AbortWithStatus(http.StatusUnauthorized)
		return false
	}
	refund()
	return true
}

func (h *Handler) Serve(c *gin.Context) {
	if !h.authenticate(c) {
		return
	}
	ctx := c.Request.Context()
	owner, err := authz.RunWithSystemBypass(ctx, "mcp-load-active-owner", func(ctx context.Context) (*ent.User, error) {
		return h.DB.User.Query().Where(user.IsOwner(true), user.StatusEQ(user.StatusActivated)).Order(ent.Asc(user.FieldID)).WithRoles().WithProjectUsers().First(ctx)
	})
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	ctx = authz.NewUserContext(contexts.WithUser(ctx, owner), owner.ID)
	r := c.Request.Clone(ctx)
	r.Header.Del("X-MCP-Token")
	r.Header.Del("Authorization")
	h.transport.ServeHTTP(c.Writer, r)
}
