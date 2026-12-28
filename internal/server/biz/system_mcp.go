// 职责: 保存内置 MCP Server 设置，以 bcrypt 校验并 AES-256-GCM 加密 token，供 Owner 按需解密读取。
// 关联文件:
//
//	internal/authz/system.go
//	internal/server/biz/system.go
//	internal/scopes/policy.go
//	internal/server/gql/system.resolvers.go
//
// 注意事项: 鉴权直接读数据库，避免多实例缓存延迟导致旧密钥继续生效。
package biz

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/scopes"
)

// MCPSettings is the private persisted representation. TokenHash is never exposed.
type MCPSettings struct {
	Enabled         bool       `json:"enabled"`
	TokenHash       string     `json:"tokenHash,omitempty"`
	TokenHint       string     `json:"tokenHint,omitempty"`
	TokenCiphertext string     `json:"tokenCiphertext,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty"`
}

// MCPSettingsView is safe for ordinary owner-facing GraphQL reads.
type MCPSettingsView struct {
	Enabled      bool       `json:"enabled"`
	HasToken     bool       `json:"hasToken"`
	CanCopyToken bool       `json:"canCopyToken"`
	TokenPreview string     `json:"tokenPreview,omitempty"`
	UpdatedAt    *time.Time `json:"updatedAt,omitempty"`
}

// UpdateMCPSettingsInput describes an atomic MCP settings update.
type UpdateMCPSettingsInput struct {
	Enabled       *bool
	Token         *string
	GenerateToken *bool
	ClearToken    *bool
}

// MCPSettingsResult returns a one-time plaintext token after rotation.
type MCPSettingsResult struct {
	Settings       *MCPSettingsView
	GeneratedToken *string
}

// MCPSettings loads the private settings from the host-owned system store.
func (s *SystemService) MCPSettings(ctx context.Context) (*MCPSettings, error) {
	settings, _, err := s.readMCP(ctx)
	return settings, err
}

func (s *SystemService) readMCP(ctx context.Context) (*MCPSettings, *ent.System, error) {
	row, err := s.querySystemRow(ctx, scopes.SystemMCPSettingsKey)
	if err != nil {
		if ent.IsNotFound(err) {
			return &MCPSettings{}, nil, nil
		}
		return nil, nil, err
	}
	var settings MCPSettings
	if err := json.Unmarshal([]byte(row.Value), &settings); err != nil {
		return nil, nil, fmt.Errorf("decode MCP settings: %w", err)
	}
	return &settings, row, nil
}

// MCPSettingsView returns a token-free representation of MCP settings.
func (s *SystemService) MCPSettingsView(ctx context.Context) (*MCPSettingsView, error) {
	settings, err := s.MCPSettings(ctx)
	if err != nil {
		return nil, err
	}
	return settings.view(), nil
}

func (m *MCPSettings) view() *MCPSettingsView {
	return &MCPSettingsView{Enabled: m.Enabled, HasToken: m.TokenHash != "", CanCopyToken: m.TokenHash != "" && m.TokenCiphertext != "", TokenPreview: m.TokenHint, UpdatedAt: m.UpdatedAt}
}

// UpdateMCPSettings validates and persists MCP settings, invalidating cached reads.
func (s *SystemService) UpdateMCPSettings(ctx context.Context, input UpdateMCPSettingsInput) (*MCPSettingsResult, error) {
	if !scopes.IsDirectOwner(ctx) {
		return nil, errors.New("MCP settings require the owner")
	}
	settings, row, err := s.readMCP(ctx)
	if err != nil {
		return nil, err
	}
	plain, err := settings.apply(ctx, s, input)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	settings.UpdatedAt = &now
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode MCP settings: %w", err)
	}
	client := s.entFromContext(ctx).System
	if row == nil {
		err = client.Create().SetKey(scopes.SystemMCPSettingsKey).SetValue(string(data)).Exec(ctx)
	} else {
		var n int
		n, err = client.Update().Where(system.ID(row.ID), system.ValueEQ(row.Value)).SetValue(string(data)).Save(ctx)
		if err == nil && n != 1 {
			return nil, errors.New("MCP settings changed concurrently; refresh and retry")
		}
	}
	if err != nil {
		return nil, errors.New("could not save MCP settings; refresh and retry")
	}
	s.invalidateSystemValueCache(ctx, scopes.SystemMCPSettingsKey)
	return &MCPSettingsResult{Settings: settings.view(), GeneratedToken: plain}, nil
}

func (settings *MCPSettings) apply(ctx context.Context, service *SystemService, input UpdateMCPSettingsInput) (*string, error) {
	clearToken := input.ClearToken != nil && *input.ClearToken
	generate := input.GenerateToken != nil && *input.GenerateToken
	plain := ""
	switch {
	case clearToken && (input.Token != nil || generate):
		return nil, errors.New("clearToken cannot be combined with token or generateToken")
	case input.Token != nil && generate:
		return nil, errors.New("provide a token or request token generation, not both")
	case clearToken:
		settings.TokenHash, settings.TokenHint, settings.TokenCiphertext = "", "", ""
	case generate:
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, fmt.Errorf("generate MCP token: %w", err)
		}
		plain = "axmcp_" + base64.RawURLEncoding.EncodeToString(random[:])
	case input.Token != nil:
		plain = *input.Token
		if utf8.RuneCountInString(plain) < 16 || len(plain) > 72 || strings.ContainsAny(plain, " \r\n\t\x00") {
			return nil, errors.New("MCP token must be at least 16 characters, at most 72 bytes, without spaces or control characters")
		}
	}
	if plain != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
		if err != nil {
			return nil, fmt.Errorf("hash MCP token: %w", err)
		}
		settings.TokenHash = string(hash)
		settings.TokenHint = maskMCPToken(plain)
		ciphertext, err := service.encryptMCPToken(ctx, plain)
		if err != nil {
			return nil, err
		}
		settings.TokenCiphertext = ciphertext
	}
	if input.Enabled != nil {
		settings.Enabled = *input.Enabled
	}
	if settings.Enabled && settings.TokenHash == "" {
		return nil, errors.New("set or generate an MCP token before enabling the server")
	}
	if plain == "" {
		return nil, nil
	}
	return &plain, nil
}

// MCPToken decrypts the current token for a direct Owner after verifying its stored hash.
func (s *SystemService) MCPToken(ctx context.Context) (*string, error) {
	if !scopes.IsDirectOwner(ctx) {
		return nil, errors.New("MCP token requires the owner")
	}
	settings, err := s.MCPSettings(ctx)
	if err != nil {
		return nil, err
	}
	if settings.TokenHash == "" || settings.TokenCiphertext == "" {
		return nil, nil
	}
	plain, err := s.decryptMCPToken(ctx, settings.TokenCiphertext)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(settings.TokenHash), []byte(plain)) != nil {
		return nil, errors.New("could not read the stored MCP token; generate or set the MCP token again")
	}
	return &plain, nil
}

const (
	mcpTokenCipherPrefix = "v1:"
	mcpTokenCipherDomain = "axonhub:mcp-token:v1"
)

func (s *SystemService) mcpTokenAEAD(ctx context.Context) (cipher.AEAD, error) {
	secretKey, err := s.SecretKey(authz.WithSystemBypass(ctx, "mcp-token-crypto"))
	if err != nil {
		return nil, fmt.Errorf("load system secret key for MCP token encryption: %w", err)
	}
	digest := sha256.Sum256([]byte(mcpTokenCipherDomain + ":" + secretKey))
	block, err := aes.NewCipher(digest[:])
	if err != nil {
		return nil, fmt.Errorf("create MCP token cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create MCP token cipher: %w", err)
	}
	return aead, nil
}

func (s *SystemService) encryptMCPToken(ctx context.Context, plain string) (string, error) {
	aead, err := s.mcpTokenAEAD(ctx)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate MCP token nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plain), []byte(mcpTokenCipherDomain))
	return mcpTokenCipherPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *SystemService) decryptMCPToken(ctx context.Context, ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, mcpTokenCipherPrefix) {
		return "", errors.New("unsupported MCP token ciphertext version")
	}
	sealed, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(ciphertext, mcpTokenCipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decode MCP token ciphertext: %w", err)
	}
	aead, err := s.mcpTokenAEAD(ctx)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", errors.New("MCP token ciphertext is too short")
	}
	nonce, body := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, body, []byte(mcpTokenCipherDomain))
	if err != nil {
		return "", fmt.Errorf("authenticate MCP token ciphertext: %w", err)
	}
	return string(plain), nil
}

// VerifyMCPToken verifies a token with bcrypt after checking the feature switch.
func (s *SystemService) VerifyMCPToken(ctx context.Context, rawToken string) (bool, error) {
	settings, err := s.MCPSettings(ctx)
	if err != nil {
		return false, err
	}
	if !settings.Enabled || settings.TokenHash == "" || len(rawToken) < 16 || len(rawToken) > 72 {
		return false, nil
	}
	return bcrypt.CompareHashAndPassword([]byte(settings.TokenHash), []byte(rawToken)) == nil, nil
}

func maskMCPToken(token string) string {
	chars := []rune(token)
	if strings.HasPrefix(token, "axmcp_") {
		return "axmcp_..." + string(chars[len(chars)-4:])
	}
	return "••••..." + string(chars[len(chars)-4:])
}
