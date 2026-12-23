package transport

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Role string

const (
	RoleViewer     Role = "viewer"
	RoleController Role = "controller"
	RoleAIGateway  Role = "ai_gateway"

	sessionCookieName = "kvm_session"
	sessionCookieTTL  = 30 * 24 * time.Hour
)

func (r Role) CanView() bool {
	return r == RoleViewer || r == RoleController || r == RoleAIGateway
}

func (r Role) CanControl() bool {
	return r == RoleController || r == RoleAIGateway
}

func (r Role) CanAction() bool {
	return r == RoleAIGateway
}

// AuthConfig authenticates HTTP and WebRTC requests via username/password
// (cookie session or HTTP Basic Auth) and/or optional scoped bearer tokens.
type AuthConfig struct {
	Username        string
	Password        string
	ViewerToken     string
	ControllerToken string
	AIGatewayToken  string
}

func (a AuthConfig) PasswordEnabled() bool {
	return a.Username != "" && a.Password != ""
}

func (a AuthConfig) Configured() bool {
	return a.PasswordEnabled() || a.ViewerToken != "" || a.ControllerToken != "" || a.AIGatewayToken != ""
}

func (a AuthConfig) ValidateCredentials(user, pass string) bool {
	if !a.PasswordEnabled() {
		return false
	}
	return equalSecret(user, a.Username) && equalSecret(pass, a.Password)
}

func (a AuthConfig) sessionKey() []byte {
	h := sha256.Sum256([]byte("kvm-node-session-v1:" + a.Username + "\x00" + a.Password))
	return h[:]
}

func (a AuthConfig) signSession(exp int64) string {
	payload := strconv.FormatInt(exp, 16)
	mac := hmac.New(sha256.New, a.sessionKey())
	_, _ = mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil))
}

func (a AuthConfig) verifySession(val string, now time.Time) bool {
	if !a.PasswordEnabled() {
		return false
	}
	parts := strings.Split(val, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	exp, err := strconv.ParseInt(parts[0], 16, 64)
	if err != nil || now.Unix() > exp {
		return false
	}
	expected := a.signSession(exp)
	return equalSecret(val, expected)
}

func (a AuthConfig) IssueSessionCookie(now time.Time) *http.Cookie {
	exp := now.Add(sessionCookieTTL)
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    a.signSession(exp.Unix()),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionCookieTTL.Seconds()),
		Expires:  exp,
	}
}

func ClearSessionCookie() *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	}
}

func (a AuthConfig) Authenticate(r *http.Request) (Role, bool) {
	if a.PasswordEnabled() {
		if c, err := r.Cookie(sessionCookieName); err == nil && a.verifySession(c.Value, time.Now()) {
			return RoleAIGateway, true
		}
		if u, p, ok := r.BasicAuth(); ok && a.ValidateCredentials(u, p) {
			return RoleAIGateway, true
		}
	}
	tok := extractToken(r)
	if tok == "" {
		return "", false
	}
	if a.AIGatewayToken != "" && equalSecret(tok, a.AIGatewayToken) {
		return RoleAIGateway, true
	}
	if a.ControllerToken != "" && equalSecret(tok, a.ControllerToken) {
		return RoleController, true
	}
	if a.ViewerToken != "" && equalSecret(tok, a.ViewerToken) {
		return RoleViewer, true
	}
	return "", false
}

func extractToken(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if strings.HasPrefix(auth, "Bearer ") || strings.HasPrefix(auth, "bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	if tok := r.Header.Get("X-KVM-Token"); tok != "" {
		return strings.TrimSpace(tok)
	}
	return ""
}

func equalSecret(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// GenerateToken produces a random 192-bit hex token for ad-hoc API sessions.
func GenerateToken() string {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf[:])
}

func auditLog(logger *log.Logger, principal string, role Role, op, detail string, err error) {
	if logger == nil {
		return
	}
	if err != nil {
		logger.Printf("[audit] principal=%s role=%s op=%s detail=%q err=%v", principal, role, op, detail, err)
		return
	}
	logger.Printf("[audit] principal=%s role=%s op=%s detail=%q ok", principal, role, op, detail)
}
