package transport

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
)

type Role string

const (
	RoleViewer     Role = "viewer"
	RoleController Role = "controller"
	RoleAIGateway  Role = "ai_gateway"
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

// AuthConfig maps bearer tokens to role scopes. A single master token can be
// supplied via AIGatewayToken (or Token) which grants full access; separate
// scoped tokens allow read-only viewers and interactive controllers.
type AuthConfig struct {
	ViewerToken     string
	ControllerToken string
	AIGatewayToken  string
}

func (a AuthConfig) Configured() bool {
	return a.ViewerToken != "" || a.ControllerToken != "" || a.AIGatewayToken != ""
}

func (a AuthConfig) Authenticate(r *http.Request) (Role, bool) {
	tok := extractToken(r)
	if tok == "" {
		return "", false
	}
	if a.AIGatewayToken != "" && equalToken(tok, a.AIGatewayToken) {
		return RoleAIGateway, true
	}
	if a.ControllerToken != "" && equalToken(tok, a.ControllerToken) {
		return RoleController, true
	}
	if a.ViewerToken != "" && equalToken(tok, a.ViewerToken) {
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

func equalToken(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// GenerateToken produces a random 192-bit hex token for ad-hoc LAN sessions.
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
