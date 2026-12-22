// Package rubrik is a small Rubrik Security Cloud (RSC) GraphQL client: the
// Hyper-V VM lookup and host rescan the hyperv_rubrik_vm data source needs.
// Ported from terraform-hyperv's internal/rubrik (itself ported from
// scripts/rubrik_assign_sla.py); the queries are verbatim from the Python and
// have not been run against a live tenant from Go.
package rubrik

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Client talks to RSC. Use New or Shared. Safe for concurrent use; the bearer
// token is exchanged once and cached for the life of the Client.
type Client struct {
	BaseURL      string // tenant root, e.g. https://acme.my.rubrik.com; tests point it at an httptest server
	ClientID     string
	ClientSecret string
	HTTP         *http.Client

	mu    sync.Mutex
	token string
}

// New returns a client for the tenant at baseURL.
func New(baseURL, id, secret string) *Client {
	return &Client{BaseURL: baseURL, ClientID: id, ClientSecret: secret, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Named is an RSC object with an id and a name (SLA domain, Hyper-V host).
type Named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// VM is a Hyper-V virtual machine as RSC knows it.
type VM struct {
	ID            string
	Name          string
	SLAID         string // effective SLA domain id ("" when none)
	SLAName       string // effective SLA domain name
	SLAAssignment string // slaAssignment as RSC reports it (Direct, Derived, Unassigned)
}

func (c *Client) base() string { return strings.TrimRight(c.BaseURL, "/") }

func (c *Client) post(ctx context.Context, url string, headers map[string]string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("Rubrik API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

// bearer returns the cached token, exchanging the client credentials for one
// on first use (POST /api/client_token {client_id, client_secret}).
func (c *Client) bearer(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	data, err := c.post(ctx, c.base()+"/api/client_token", nil,
		map[string]string{"client_id": c.ClientID, "client_secret": c.ClientSecret})
	if err != nil {
		return "", fmt.Errorf("Rubrik authentication failed: %w", err)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("Rubrik authentication failed: no access_token in response")
	}
	c.token = out.AccessToken
	return c.token, nil
}

// gql runs one query/mutation and decodes data into out. Variables are
// omitted when empty and any "errors" member is a failure.
func (c *Client) gql(ctx context.Context, query string, vars map[string]any, out any) error {
	tok, err := c.bearer(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{"query": query}
	if len(vars) > 0 {
		payload["variables"] = vars
	}
	data, err := c.post(ctx, c.base()+"/api/graphql", map[string]string{"Authorization": "Bearer " + tok}, payload)
	if err != nil {
		return err
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("Rubrik API: bad JSON response: %w", err)
	}
	if len(env.Errors) > 0 && string(env.Errors) != "null" {
		return fmt.Errorf("Rubrik GraphQL errors: %s", env.Errors)
	}
	if out == nil || len(env.Data) == 0 {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

// LookupVMs returns every Hyper-V VM whose name equals name
// (case-insensitively; the server-side NAME_EXACT_MATCH filter is trusted
// only as a prefilter).
func (c *Client) LookupVMs(ctx context.Context, name string) ([]VM, error) {
	var d struct {
		VMs struct {
			Nodes []struct {
				ID                 string `json:"id"`
				Name               string `json:"name"`
				EffectiveSLADomain *Named `json:"effectiveSlaDomain"`
				SLAAssignment      string `json:"slaAssignment"`
			} `json:"nodes"`
		} `json:"hypervVirtualMachines"`
	}
	err := c.gql(ctx, `
        query LookupVm($name: [String!]!) {
          hypervVirtualMachines(
            filter: [{ field: NAME_EXACT_MATCH, texts: $name }]
          ) {
            nodes {
              id
              name
              effectiveSlaDomain { id name }
              slaAssignment
            }
          }
        }
    `, map[string]any{"name": []string{name}}, &d)
	if err != nil {
		return nil, err
	}
	var out []VM
	for _, n := range d.VMs.Nodes {
		if !strings.EqualFold(n.Name, name) {
			continue
		}
		vm := VM{ID: n.ID, Name: n.Name, SLAAssignment: n.SLAAssignment}
		if n.EffectiveSLADomain != nil {
			vm.SLAID, vm.SLAName = n.EffectiveSLADomain.ID, n.EffectiveSLADomain.Name
		}
		out = append(out, vm)
	}
	return out, nil
}

// ListHypervServers returns every Hyper-V host registered in RSC.
func (c *Client) ListHypervServers(ctx context.Context) ([]Named, error) {
	var d struct {
		Servers struct {
			Edges []struct {
				Node Named `json:"node"`
			} `json:"edges"`
		} `json:"hypervServersPaginated"`
	}
	err := c.gql(ctx, `
        query ListHypervServers {
          hypervServersPaginated {
            edges { node { id name } }
          }
        }
    `, nil, &d)
	if err != nil {
		return nil, err
	}
	out := make([]Named, 0, len(d.Servers.Edges))
	for _, e := range d.Servers.Edges {
		out = append(out, e.Node)
	}
	return out, nil
}

// RefreshHypervServer triggers an on-demand inventory rescan of a Hyper-V host.
func (c *Client) RefreshHypervServer(ctx context.Context, serverID string) error {
	return c.gql(ctx, `
        mutation RefreshHypervServer($input: RefreshHypervServerInput!) {
          refreshHypervServer(input: $input) { id status }
        }
    `, map[string]any{"input": map[string]any{"id": serverID}}, nil)
}
