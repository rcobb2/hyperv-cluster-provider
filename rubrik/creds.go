package rubrik

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
)

// Environment variables shared with the Polaris (RSC) provider.
const (
	EnvCredentials = "RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS" // JSON content
	EnvFile        = "RUBRIK_POLARIS_SERVICEACCOUNT_FILE"        // path to the JSON file
)

// ErrNoCredentials means no service account was configured anywhere.
var ErrNoCredentials = errors.New("no Rubrik credentials: set the provider's rubrik_credentials, " +
	EnvCredentials + " (JSON content) or " + EnvFile + " (path to the service-account JSON file)")

// ServiceAccount is the RSC service-account JSON.
type ServiceAccount struct {
	Name           string `json:"name"`
	ClientID       string `json:"client_id"`
	ClientSecret   string `json:"client_secret"`
	AccessTokenURI string `json:"access_token_uri"`
}

// ParseServiceAccount decodes and validates service-account JSON.
func ParseServiceAccount(data []byte) (ServiceAccount, error) {
	var sa ServiceAccount
	if err := json.Unmarshal(data, &sa); err != nil {
		return sa, fmt.Errorf("invalid Rubrik service-account JSON: %w", err)
	}
	if sa.ClientID == "" || sa.ClientSecret == "" || sa.AccessTokenURI == "" {
		return sa, errors.New("invalid Rubrik service-account JSON: client_id, client_secret and access_token_uri are required")
	}
	if _, err := sa.BaseURL(); err != nil {
		return sa, err
	}
	return sa, nil
}

// BaseURL derives the RSC tenant root from access_token_uri
// (https://<tenant>.my.rubrik.com/api/client_token → https://<tenant>.my.rubrik.com).
func (sa ServiceAccount) BaseURL() (string, error) {
	u, err := url.Parse(sa.AccessTokenURI)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid Rubrik access_token_uri %q", sa.AccessTokenURI)
	}
	return u.Scheme + "://" + u.Host, nil
}

// Resolve finds the service account. Precedence: the provider attribute
// (JSON content, or a path to the JSON file), then
// RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS (content), then
// RUBRIK_POLARIS_SERVICEACCOUNT_FILE (path). readFile may be nil (os.ReadFile).
func Resolve(attr string, getenv func(string) string, readFile func(string) ([]byte, error)) (ServiceAccount, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if readFile == nil {
		readFile = os.ReadFile
	}
	fromFile := func(p string) (ServiceAccount, error) {
		b, err := readFile(p)
		if err != nil {
			return ServiceAccount{}, fmt.Errorf("reading Rubrik service-account file: %w", err)
		}
		return ParseServiceAccount(b)
	}
	if a := strings.TrimSpace(attr); a != "" {
		if strings.HasPrefix(a, "{") {
			return ParseServiceAccount([]byte(a))
		}
		return fromFile(a)
	}
	if v := strings.TrimSpace(getenv(EnvCredentials)); v != "" {
		return ParseServiceAccount([]byte(v))
	}
	if p := strings.TrimSpace(getenv(EnvFile)); p != "" {
		return fromFile(p)
	}
	return ServiceAccount{}, ErrNoCredentials
}

var (
	sharedMu sync.Mutex
	shared   = map[ServiceAccount]*Client{}
)

// Shared returns the process-wide client for sa so the token exchange happens
// once per run however many data sources read in parallel.
func Shared(sa ServiceAccount) (*Client, error) {
	base, err := sa.BaseURL()
	if err != nil {
		return nil, err
	}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if c, ok := shared[sa]; ok {
		return c, nil
	}
	c := New(base, sa.ClientID, sa.ClientSecret)
	shared[sa] = c
	return c, nil
}
