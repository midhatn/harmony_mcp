package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Client represents a registered OAuth 2.1 client (via DCR, CIMD, or static config).
type Client struct {
	ClientID                string    `json:"client_id"`
	ClientSecretHash        string    `json:"client_secret_hash,omitempty"`
	ClientName              string    `json:"client_name,omitempty"`
	RedirectURIs            []string  `json:"redirect_uris"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method"`
	CreatedAt               time.Time `json:"created_at"`
	Source                  string    `json:"source"` // "dcr", "cimd", "static"
}

// TokenRecord represents an issued access or refresh token stored by SHA-256 hash.
type TokenRecord struct {
	TokenHash  string    `json:"token_hash"`
	ClientID   string    `json:"client_id"`
	ClientName string    `json:"client_name,omitempty"`
	Scopes     []string  `json:"scopes"`
	Resource   string    `json:"resource,omitempty"`
	IssuedAt   time.Time `json:"issued_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type persistedState struct {
	Clients       map[string]*Client      `json:"clients"`
	AccessTokens  map[string]*TokenRecord `json:"access_tokens"`
	RefreshTokens map[string]*TokenRecord `json:"refresh_tokens"`
}

// Store persists OAuth clients and hashed tokens (DPAPI-encrypted on Windows).
type Store struct {
	mu          sync.Mutex
	filePath    string
	state       persistedState
	lastInfo    os.FileInfo
	lastModTime time.Time
	lastSize    int64
}

// NewStore opens or creates the encrypted OAuth state store at filePath.
// If filePath is empty, the store operates in memory only (useful for tests).
func NewStore(filePath string) (*Store, error) {
	s := &Store{
		filePath: filePath,
		state: persistedState{
			Clients:       make(map[string]*Client),
			AccessTokens:  make(map[string]*TokenRecord),
			RefreshTokens: make(map[string]*TokenRecord),
		},
	}
	if filePath == "" {
		return s, nil
	}
	if err := s.loadFromDiskLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) loadFromDiskLocked() error {
	if s.filePath == "" {
		return nil
	}
	info, statErr := os.Stat(s.filePath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			s.state = persistedState{
				Clients:       make(map[string]*Client),
				AccessTokens:  make(map[string]*TokenRecord),
				RefreshTokens: make(map[string]*TokenRecord),
			}
			s.lastInfo = nil
			s.lastModTime = time.Time{}
			s.lastSize = 0
			return nil
		}
		return fmt.Errorf("stat oauth state %q: %w", s.filePath, statErr)
	}
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read oauth state %q: %w", s.filePath, err)
	}
	if len(data) == 0 {
		s.state = persistedState{
			Clients:       make(map[string]*Client),
			AccessTokens:  make(map[string]*TokenRecord),
			RefreshTokens: make(map[string]*TokenRecord),
		}
		s.recordStatLocked(info)
		return nil
	}
	plain, err := unprotectData(data)
	if err != nil {
		return fmt.Errorf("decrypt oauth state: %w", err)
	}
	var loaded persistedState
	if err := json.Unmarshal(plain, &loaded); err != nil {
		return fmt.Errorf("decode oauth state: %w", err)
	}
	if loaded.Clients == nil {
		loaded.Clients = make(map[string]*Client)
	}
	if loaded.AccessTokens == nil {
		loaded.AccessTokens = make(map[string]*TokenRecord)
	}
	if loaded.RefreshTokens == nil {
		loaded.RefreshTokens = make(map[string]*TokenRecord)
	}
	s.state = loaded
	s.pruneExpiredLocked()
	s.recordStatLocked(info)
	return nil
}

func (s *Store) recordStatLocked(info os.FileInfo) {
	if info == nil {
		return
	}
	s.lastInfo = info
	s.lastModTime = info.ModTime()
	s.lastSize = info.Size()
}

// syncFromDiskLocked reloads oauth_state.dat whenever an external process (such as
// `harmony-mcp revoke`) atomically replaced or removed the file on disk.
func (s *Store) syncFromDiskLocked() {
	if s.filePath == "" {
		return
	}
	info, err := os.Stat(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && s.lastInfo != nil {
			_ = s.loadFromDiskLocked()
		}
		return
	}
	if s.lastInfo == nil || !os.SameFile(info, s.lastInfo) || !info.ModTime().Equal(s.lastModTime) || info.Size() != s.lastSize {
		_ = s.loadFromDiskLocked()
	}
}

func (s *Store) saveLocked() error {
	if s.filePath == "" {
		return nil
	}
	dir := filepath.Dir(s.filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	plain, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	enc, err := protectData(plain)
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".oauth_state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if _, err := tmpFile.Write(enc); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, s.filePath); err != nil {
		cleanup()
		return err
	}
	if info, err := os.Stat(s.filePath); err == nil {
		s.recordStatLocked(info)
	}
	return nil
}

func (s *Store) pruneExpiredLocked() {
	now := time.Now()
	for k, t := range s.state.AccessTokens {
		if now.After(t.ExpiresAt) {
			delete(s.state.AccessTokens, k)
		}
	}
	for k, t := range s.state.RefreshTokens {
		if now.After(t.ExpiresAt) {
			delete(s.state.RefreshTokens, k)
		}
	}
}

func (s *Store) PutClient(c *Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	cp := *c
	s.state.Clients[c.ClientID] = &cp
	return s.saveLocked()
}

func (s *Store) CountClientsBySource(source string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	n := 0
	for _, c := range s.state.Clients {
		if c.Source == source {
			n++
		}
	}
	return n
}

func (s *Store) GetClient(clientID string) (*Client, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	c, ok := s.state.Clients[clientID]
	if !ok {
		return nil, false
	}
	cp := *c
	return &cp, true
}

func (s *Store) ListClients() []*Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	out := make([]*Client, 0, len(s.state.Clients))
	for _, c := range s.state.Clients {
		cp := *c
		out = append(out, &cp)
	}
	return out
}

func (s *Store) PutTokens(access, refresh *TokenRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	s.pruneExpiredLocked()
	if access != nil {
		cp := *access
		s.state.AccessTokens[access.TokenHash] = &cp
	}
	if refresh != nil {
		cp := *refresh
		s.state.RefreshTokens[refresh.TokenHash] = &cp
	}
	return s.saveLocked()
}

func (s *Store) GetAccessToken(rawToken string) (*TokenRecord, bool) {
	h := hashSecret(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	rec, ok := s.state.AccessTokens[h]
	if !ok {
		return nil, false
	}
	cp := *rec
	return &cp, true
}

func (s *Store) GetRefreshToken(rawToken string) (*TokenRecord, bool) {
	h := hashSecret(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	rec, ok := s.state.RefreshTokens[h]
	if !ok {
		return nil, false
	}
	cp := *rec
	return &cp, true
}

func (s *Store) ConsumeRefreshToken(rawToken string) (*TokenRecord, bool) {
	h := hashSecret(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	rec, ok := s.state.RefreshTokens[h]
	if !ok {
		return nil, false
	}
	delete(s.state.RefreshTokens, h)
	_ = s.saveLocked()
	cp := *rec
	return &cp, true
}

func (s *Store) RevokeToken(rawToken string) error {
	h := hashSecret(rawToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	delete(s.state.AccessTokens, h)
	delete(s.state.RefreshTokens, h)
	return s.saveLocked()
}

// RevokeAll invalidates all tokens and clears all non-static clients.
func (s *Store) RevokeAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	s.state.AccessTokens = make(map[string]*TokenRecord)
	s.state.RefreshTokens = make(map[string]*TokenRecord)
	for id, c := range s.state.Clients {
		if c.Source != "static" {
			delete(s.state.Clients, id)
		}
	}
	return s.saveLocked()
}

// Stats returns counts of registered clients and active tokens.
func (s *Store) Stats() (clients, accessTokens, refreshTokens int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFromDiskLocked()
	s.pruneExpiredLocked()
	return len(s.state.Clients), len(s.state.AccessTokens), len(s.state.RefreshTokens)
}

func hashSecret(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
