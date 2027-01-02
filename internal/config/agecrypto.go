package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/digiogithub/pando/internal/llm/models"
)

const encryptedValuePrefix = "age1:"
const ageKeysDirName = "keys"
const agePublicKeyFileName = "config.age.pub"
const agePrivateKeyFileName = "config.age.txt"
const defaultAgeKeySetName = "default"

type ageKeyManager struct {
	identity  *age.X25519Identity
	recipient age.Recipient
}

func pandoConfigHome() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to resolve home directory: %w", err)
	}
	return filepath.Join(homeDir, ".config", appName()), nil
}

func normalizeAgeKeySetName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return defaultAgeKeySetName
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	result := strings.Trim(b.String(), "-.")
	if result == "" {
		return defaultAgeKeySetName
	}
	return result
}

func activeAgeKeySetName(cfg *Config) string {
	if override := strings.TrimSpace(AgeKeysOverride()); override != "" {
		return normalizeAgeKeySetName(override)
	}
	if cfg != nil && strings.TrimSpace(cfg.AgeKeys) != "" {
		return normalizeAgeKeySetName(cfg.AgeKeys)
	}
	return defaultAgeKeySetName
}

func pandoAgeKeyPaths(cfg *Config) (dir, publicKeyPath, privateKeyPath string, err error) {
	baseDir, err := pandoConfigHome()
	if err != nil {
		return "", "", "", err
	}
	dir = filepath.Join(baseDir, ageKeysDirName, activeAgeKeySetName(cfg))
	return dir, filepath.Join(dir, agePublicKeyFileName), filepath.Join(dir, agePrivateKeyFileName), nil
}

func loadOrCreateAgeKeyManager(cfg *Config) (*ageKeyManager, error) {
	keyDir, publicKeyPath, privateKeyPath, err := pandoAgeKeyPaths(cfg)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create age key directory: %w", err)
	}
	identity, err := loadAgeIdentity(privateKeyPath)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		identity, err = age.GenerateX25519Identity()
		if err != nil {
			return nil, fmt.Errorf("failed to generate age identity: %w", err)
		}
		if err := os.WriteFile(privateKeyPath, []byte(identity.String()+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("failed to write age private key: %w", err)
		}
	}
	if err := os.WriteFile(publicKeyPath, []byte(identity.Recipient().String()+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("failed to write age public key: %w", err)
	}
	return &ageKeyManager{identity: identity, recipient: identity.Recipient()}, nil
}

func loadAgeIdentity(path string) (*age.X25519Identity, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read age private key: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		identity, err := age.ParseX25519Identity(line)
		if err != nil {
			return nil, fmt.Errorf("failed to parse age private key: %w", err)
		}
		return identity, nil
	}
	return nil, fmt.Errorf("age private key file %s does not contain a valid identity", path)
}

func encryptSecretString(cfg *Config, value string) (string, error) {
	if strings.TrimSpace(value) == "" || strings.HasPrefix(value, encryptedValuePrefix) {
		return value, nil
	}
	if IsSecretRef(value) {
		// An "env:NAME" reference holds no secret; keep it readable in the file.
		return value, nil
	}
	km, err := loadOrCreateAgeKeyManager(cfg)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, km.recipient)
	if err != nil {
		return "", fmt.Errorf("failed to initialize age encryption: %w", err)
	}
	if _, err := io.WriteString(w, value); err != nil {
		return "", fmt.Errorf("failed to encrypt value: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("failed to finalize age encryption: %w", err)
	}
	return encryptedValuePrefix + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func decryptSecretString(cfg *Config, value string) (string, error) {
	if !strings.HasPrefix(value, encryptedValuePrefix) {
		return value, nil
	}
	payload := strings.TrimPrefix(value, encryptedValuePrefix)
	ciphertext, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("failed to decode encrypted value: %w", err)
	}
	km, err := loadOrCreateAgeKeyManager(cfg)
	if err != nil {
		return "", err
	}
	r, err := age.Decrypt(bytes.NewReader(ciphertext), km.identity)
	if err != nil {
		return "", fmt.Errorf("failed to decrypt value: %w", err)
	}
	plaintext, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("failed to read decrypted value: %w", err)
	}
	return string(plaintext), nil
}

func TransformSecretString(value string) (string, error) {
	cfg := Get()
	if strings.HasPrefix(strings.TrimSpace(value), encryptedValuePrefix) {
		return decryptSecretString(cfg, value)
	}
	return encryptSecretString(cfg, value)
}

// EncryptSecretString is a thin exported wrapper around encryptSecretString
// for packages outside internal/config (e.g. internal/mcpauth) that need to
// encrypt a single value at rest using the same AGE key management and
// "age1:"-prefixed envelope .pando.toml secrets use, without duplicating any
// key-handling logic. An empty value or one already carrying the
// encryptedValuePrefix is returned unchanged (idempotent).
func EncryptSecretString(value string) (string, error) {
	cfg := Get()
	return encryptSecretString(cfg, value)
}

// DecryptSecretString is a thin exported wrapper around decryptSecretString
// for packages outside internal/config. A value without the "age1:" prefix
// is returned unchanged, so callers can pass plaintext (e.g. from a
// pre-encryption legacy file) through safely.
func DecryptSecretString(value string) (string, error) {
	cfg := Get()
	return decryptSecretString(cfg, value)
}

// IsEncryptedSecretString reports whether value carries the "age1:" envelope
// prefix this package uses for encrypted-at-rest values, without attempting
// to decrypt it. Useful for callers that want to distinguish "already
// encrypted" from "plaintext" without triggering key loading/generation.
func IsEncryptedSecretString(value string) bool {
	return strings.HasPrefix(value, encryptedValuePrefix)
}

func resolveMCPServerSecrets(cfg *Config, server MCPServer) (MCPServer, error) {
	resolved := server
	var err error

	resolved.Command, err = decryptSecretString(cfg, server.Command)
	if err != nil {
		return MCPServer{}, fmt.Errorf("decrypt MCP command: %w", err)
	}
	resolved.URL, err = decryptSecretString(cfg, server.URL)
	if err != nil {
		return MCPServer{}, fmt.Errorf("decrypt MCP url: %w", err)
	}
	resolved.Timeout = server.Timeout
	if len(server.Args) > 0 {
		resolved.Args = make([]string, len(server.Args))
		for i, arg := range server.Args {
			resolved.Args[i], err = decryptSecretString(cfg, arg)
			if err != nil {
				return MCPServer{}, fmt.Errorf("decrypt MCP arg %d: %w", i, err)
			}
		}
	}
	if len(server.Env) > 0 {
		resolved.Env = make([]string, len(server.Env))
		for i, entry := range server.Env {
			parts := strings.SplitN(entry, "=", 2)
			if len(parts) != 2 {
				resolved.Env[i], err = decryptSecretString(cfg, entry)
				if err != nil {
					return MCPServer{}, fmt.Errorf("decrypt MCP env %d: %w", i, err)
				}
				continue
			}
			value, err := decryptSecretString(cfg, parts[1])
			if err != nil {
				return MCPServer{}, fmt.Errorf("decrypt MCP env %s[%d]: %w", parts[0], i, err)
			}
			resolved.Env[i] = parts[0] + "=" + value
		}
	}
	if len(server.Headers) > 0 {
		resolved.Headers = cloneStringMap(server.Headers)
		for key, value := range resolved.Headers {
			resolved.Headers[key], err = decryptSecretString(cfg, value)
			if err != nil {
				return MCPServer{}, fmt.Errorf("decrypt MCP header %s: %w", key, err)
			}
		}
	}
	if server.Auth != nil {
		auth := *server.Auth
		auth.Token, err = decryptSecretString(cfg, server.Auth.Token)
		if err != nil {
			return MCPServer{}, fmt.Errorf("decrypt MCP auth token: %w", err)
		}
		auth.Username, err = decryptSecretString(cfg, server.Auth.Username)
		if err != nil {
			return MCPServer{}, fmt.Errorf("decrypt MCP auth username: %w", err)
		}
		auth.Password, err = decryptSecretString(cfg, server.Auth.Password)
		if err != nil {
			return MCPServer{}, fmt.Errorf("decrypt MCP auth password: %w", err)
		}
		auth.ClientKeyPassword, err = decryptSecretString(cfg, server.Auth.ClientKeyPassword)
		if err != nil {
			return MCPServer{}, fmt.Errorf("decrypt MCP auth client key password: %w", err)
		}
		if server.Auth.OAuth != nil {
			oauth := *server.Auth.OAuth
			oauth.ClientID, err = decryptSecretString(cfg, server.Auth.OAuth.ClientID)
			if err != nil {
				return MCPServer{}, fmt.Errorf("decrypt MCP auth oauth client id: %w", err)
			}
			oauth.ClientSecret, err = decryptSecretString(cfg, server.Auth.OAuth.ClientSecret)
			if err != nil {
				return MCPServer{}, fmt.Errorf("decrypt MCP auth oauth client secret: %w", err)
			}
			auth.OAuth = &oauth
		}
		resolved.Auth = &auth
	}
	return resolved, nil
}

// ResolveMCPServerSecrets decrypts a server with the keys of the configuration in effect.
func ResolveMCPServerSecrets(server MCPServer) (MCPServer, error) {
	return resolveMCPServerSecrets(Get(), server)
}

func encryptSensitiveConfigFields(cfg *Config, in *Config) (*Config, error) {
	if in == nil {
		return nil, nil
	}
	out := *in
	out.MCPServers = make(map[string]MCPServer, len(in.MCPServers))
	for name, server := range in.MCPServers {
		cloned := server
		if len(server.Env) > 0 {
			cloned.Env = make([]string, len(server.Env))
			for i, entry := range server.Env {
				parts := strings.SplitN(entry, "=", 2)
				if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
					cloned.Env[i] = entry
					continue
				}
				encrypted, err := encryptSecretString(cfg, parts[1])
				if err != nil {
					return nil, fmt.Errorf("encrypt MCP env %s[%d]: %w", name, i, err)
				}
				cloned.Env[i] = parts[0] + "=" + encrypted
			}
		}
		if len(server.Headers) > 0 {
			cloned.Headers = make(map[string]string, len(server.Headers))
			for key, value := range server.Headers {
				encrypted, err := encryptSecretString(cfg, value)
				if err != nil {
					return nil, fmt.Errorf("encrypt MCP header %s.%s: %w", name, key, err)
				}
				cloned.Headers[key] = encrypted
			}
		}
		if server.Auth != nil {
			auth := *server.Auth
			encToken, err := encryptSecretString(cfg, server.Auth.Token)
			if err != nil {
				return nil, fmt.Errorf("encrypt MCP auth token for %s: %w", name, err)
			}
			auth.Token = encToken
			encPassword, err := encryptSecretString(cfg, server.Auth.Password)
			if err != nil {
				return nil, fmt.Errorf("encrypt MCP auth password for %s: %w", name, err)
			}
			auth.Password = encPassword
			encClientKeyPassword, err := encryptSecretString(cfg, server.Auth.ClientKeyPassword)
			if err != nil {
				return nil, fmt.Errorf("encrypt MCP auth client key password for %s: %w", name, err)
			}
			auth.ClientKeyPassword = encClientKeyPassword
			// Username, HeaderName, and the TLS file paths / SkipTLSVerify
			// flag are not secrets and are kept in clear.
			if server.Auth.OAuth != nil {
				oauth := *server.Auth.OAuth
				encSecret, err := encryptSecretString(cfg, server.Auth.OAuth.ClientSecret)
				if err != nil {
					return nil, fmt.Errorf("encrypt MCP auth oauth client secret for %s: %w", name, err)
				}
				oauth.ClientSecret = encSecret
				// ClientID is not a secret and is kept in clear.
				auth.OAuth = &oauth
			}
			cloned.Auth = &auth
		}
		out.MCPServers[name] = cloned
	}
	out.InternalTools = in.InternalTools
	var err error
	out.InternalTools.BraveAPIKey, err = encryptSecretString(cfg, in.InternalTools.BraveAPIKey)
	if err != nil {
		return nil, err
	}
	out.InternalTools.PerplexityAPIKey, err = encryptSecretString(cfg, in.InternalTools.PerplexityAPIKey)
	if err != nil {
		return nil, err
	}
	out.InternalTools.ExaAPIKey, err = encryptSecretString(cfg, in.InternalTools.ExaAPIKey)
	if err != nil {
		return nil, err
	}
	out.InternalTools.SourcegraphToken, err = encryptSecretString(cfg, in.InternalTools.SourcegraphToken)
	if err != nil {
		return nil, err
	}
	// Encrypt provider API keys (legacy map)
	if len(in.Providers) > 0 {
		out.Providers = make(map[models.ModelProvider]Provider, len(in.Providers))
		for name, p := range in.Providers {
			cloned := p
			cloned.APIKey, err = encryptSecretString(cfg, p.APIKey)
			if err != nil {
				return nil, fmt.Errorf("encrypt provider %s APIKey: %w", name, err)
			}
			out.Providers[name] = cloned
		}
	}
	// Encrypt providerAccounts API keys (new format)
	if len(in.ProviderAccounts) > 0 {
		out.ProviderAccounts = make([]ProviderAccount, len(in.ProviderAccounts))
		copy(out.ProviderAccounts, in.ProviderAccounts)
		for i, acc := range in.ProviderAccounts {
			out.ProviderAccounts[i].APIKey, err = encryptSecretString(cfg, acc.APIKey)
			if err != nil {
				return nil, fmt.Errorf("encrypt providerAccount %s APIKey: %w", acc.ID, err)
			}
		}
	}
	// Encrypt basic-auth passwords
	if len(in.Server.BasicAuth.Users) > 0 {
		out.Server.BasicAuth.Users = make([]BasicAuthUser, len(in.Server.BasicAuth.Users))
		copy(out.Server.BasicAuth.Users, in.Server.BasicAuth.Users)
		for i, user := range in.Server.BasicAuth.Users {
			out.Server.BasicAuth.Users[i].Password, err = encryptSecretString(cfg, user.Password)
			if err != nil {
				return nil, fmt.Errorf("encrypt basic auth password for %s: %w", user.Username, err)
			}
		}
	}
	// Encrypt the model auto mode decision router API key
	out.DecisionModel.Router.APIKey, err = encryptSecretString(cfg, in.DecisionModel.Router.APIKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt decisionModel router APIKey: %w", err)
	}
	// A legacy router (pre-decisionModel files) is kept encrypted until migrated.
	if in.ModelAutoMode.LegacyRouter != nil {
		legacy := *in.ModelAutoMode.LegacyRouter
		legacy.APIKey, err = encryptSecretString(cfg, legacy.APIKey)
		if err != nil {
			return nil, fmt.Errorf("encrypt legacy modelAutoMode router APIKey: %w", err)
		}
		out.ModelAutoMode.LegacyRouter = &legacy
	}
	// Encrypt remembrances embedding API keys
	out.Remembrances.DocumentEmbeddingAPIKey, err = encryptSecretString(cfg, in.Remembrances.DocumentEmbeddingAPIKey)
	if err != nil {
		return nil, err
	}
	out.Remembrances.CodeEmbeddingAPIKey, err = encryptSecretString(cfg, in.Remembrances.CodeEmbeddingAPIKey)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func decryptSensitiveConfigFields(cfg *Config, in *Config) error {
	if in == nil {
		return nil
	}
	var err error
	in.InternalTools.BraveAPIKey, err = decryptSecretString(cfg, in.InternalTools.BraveAPIKey)
	if err != nil {
		return err
	}
	in.InternalTools.PerplexityAPIKey, err = decryptSecretString(cfg, in.InternalTools.PerplexityAPIKey)
	if err != nil {
		return err
	}
	in.InternalTools.ExaAPIKey, err = decryptSecretString(cfg, in.InternalTools.ExaAPIKey)
	if err != nil {
		return err
	}
	in.InternalTools.SourcegraphToken, err = decryptSecretString(cfg, in.InternalTools.SourcegraphToken)
	if err != nil {
		return err
	}
	// Decrypt provider API keys (legacy map)
	for name, p := range in.Providers {
		decrypted, err := decryptSecretString(cfg, p.APIKey)
		if err != nil {
			return fmt.Errorf("decrypt provider %s APIKey: %w", name, err)
		}
		p.APIKey = decrypted
		in.Providers[name] = p
	}
	// Decrypt providerAccounts API keys (new format)
	for i, acc := range in.ProviderAccounts {
		decrypted, err := decryptSecretString(cfg, acc.APIKey)
		if err != nil {
			return fmt.Errorf("decrypt providerAccount %s APIKey: %w", acc.ID, err)
		}
		in.ProviderAccounts[i].APIKey = decrypted
	}
	// Decrypt basic-auth passwords
	for i, user := range in.Server.BasicAuth.Users {
		decrypted, err := decryptSecretString(cfg, user.Password)
		if err != nil {
			return fmt.Errorf("decrypt basic auth password for %s: %w", user.Username, err)
		}
		in.Server.BasicAuth.Users[i].Password = decrypted
	}
	// Decrypt the model auto mode decision router API key
	in.DecisionModel.Router.APIKey, err = decryptSecretString(cfg, in.DecisionModel.Router.APIKey)
	if err != nil {
		return fmt.Errorf("decrypt decisionModel router APIKey: %w", err)
	}
	if in.ModelAutoMode.LegacyRouter != nil {
		legacy := *in.ModelAutoMode.LegacyRouter
		legacy.APIKey, err = decryptSecretString(cfg, legacy.APIKey)
		if err != nil {
			return fmt.Errorf("decrypt legacy modelAutoMode router APIKey: %w", err)
		}
		in.ModelAutoMode.LegacyRouter = &legacy
	}
	// Decrypt remembrances embedding API keys
	in.Remembrances.DocumentEmbeddingAPIKey, err = decryptSecretString(cfg, in.Remembrances.DocumentEmbeddingAPIKey)
	if err != nil {
		return err
	}
	in.Remembrances.CodeEmbeddingAPIKey, err = decryptSecretString(cfg, in.Remembrances.CodeEmbeddingAPIKey)
	if err != nil {
		return err
	}
	for name, server := range in.MCPServers {
		updated, err := resolveMCPServerSecrets(cfg, server)
		if err != nil {
			return fmt.Errorf("decrypt MCP server %s: %w", name, err)
		}
		in.MCPServers[name] = updated
	}
	return nil
}
